package access

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestLoadEmbeddedFileIsValid(t *testing.T) {
	m := Load()
	if m.Version != 1 || len(m.APIs) != 10 || len(m.Roles) != 2 {
		t.Fatalf("manifest: %+v", m)
	}
}

func TestCommandsInManifestOrder(t *testing.T) {
	want := []string{"check", "install", "install-router", "uninstall", "workloads", "onboard", "offboard", "connect", "disconnect"}
	if got := Commands(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestStepsFollowRuling1(t *testing.T) {
	want := map[string][]string{
		"check":          {"read"},
		"install":        {"read", "apis", "roles", "serviceAccount", "projectBindings", "tag", "database", "queue", "logView"},
		"install-router": {"image", "cloudRun", "neg", "job"},
		"uninstall":      {"read", "job", "neg", "cloudRun", "logView", "queue", "database", "projectBindings", "tag", "serviceAccount", "roles", "rolesDelete"},
		"workloads":      {"invoke"},
		"onboard":        {"invoke", "tag", "requestLogs", "resourceCheck"},
		"offboard":       {"invoke", "tag", "requestLogs"},
		"connect": {"read", "apis", "federation", "serviceAccounts", "roles", "projectBindings", "folderBindings", "organizationBindings",
			"controller", "tag"},
		"disconnect": {"read", "controller", "tag", "projectBindings", "folderBindings", "organizationBindings", "roles", "rolesDelete",
			"serviceAccounts", "federation"},
	}
	for c, steps := range want {
		if got := Steps(c); !reflect.DeepEqual(got, steps) {
			t.Errorf("%s: got %v want %v", c, got, steps)
		}
	}
	if Steps("nope") != nil || Needs("nope") != nil {
		t.Error("unknown command")
	}
}

func TestNeedsIsSortedUniqueUnion(t *testing.T) {
	n := Needs("install")
	if !slices.IsSorted(n) || len(slices.Compact(slices.Clone(n))) != len(n) {
		t.Fatalf("not sorted/unique: %v", n)
	}
	for _, p := range []string{"resourcemanager.projects.setIamPolicy", "iam.roles.create", "cloudtasks.queues.create"} {
		if !slices.Contains(n, p) {
			t.Errorf("missing %s", p)
		}
	}
	if slices.Contains(Needs("check"), "resourcemanager.projects.setIamPolicy") {
		t.Error("check needs setIamPolicy")
	}
	if len(Needs("check")) != 4 {
		t.Errorf("check: %v", Needs("check"))
	}
}

func TestFeaturesAreCheckedAndAddTheirOperatorPermissions(t *testing.T) {
	if got := FeatureNames(); !reflect.DeepEqual(got, []string{"cloud-sql", "gke", "upgrades"}) {
		t.Fatalf("got %v", got)
	}
	if CheckFeatures([]string{"gke"}) != nil || CheckFeatures([]string{"gke", "nope"}) == nil {
		t.Error("CheckFeatures")
	}
	if slices.Contains(Needs("onboard"), "cloudsql.instances.createTagBinding") {
		t.Error("the base onboard needs a feature's permission")
	}
	if !slices.Contains(NeedsWith("onboard", []string{"cloud-sql"}), "cloudsql.instances.createTagBinding") ||
		slices.Contains(NeedsWith("onboard", []string{"cloud-sql"}), "container.roles.escalate") {
		t.Error("NeedsWith")
	}
	if !reflect.DeepEqual(NeedsWith("install", []string{"cloud-sql", "gke"}), Needs("install")) {
		t.Error("the features add nothing to install")
	}
}

// install-router's image step is for a router image of the customer's own only: its permissions can be left out, and a
// permission another step needs too stays.
func TestNeedsWithoutLeavesOutTheStepsSkipped(t *testing.T) {
	image := Load().perms["install-router"]["image"]
	without := NeedsWithout("install-router", nil, "image")
	if len(image) == 0 || len(without) != len(NeedsWith("install-router", nil))-len(image) ||
		slices.ContainsFunc(without, func(p string) bool { return slices.Contains(image, p) }) {
		t.Fatalf("%v without %v", without, image)
	}
	if !slices.Contains(NeedsWithout("install-router", nil, "job"), "iam.serviceAccounts.actAs") {
		t.Fatal("cloudRun's iam.serviceAccounts.actAs left out with job's")
	}
	if !slices.Equal(NeedsWithout("install", []string{"gke"}, "image"), NeedsWith("install", []string{"gke"})) {
		t.Fatal("a step the command does not have changed its permissions")
	}
	if NeedsWithout("nope", nil) != nil {
		t.Fatal("an unknown command needs something")
	}
}

// The manager's section (Google Cloud manager design §4.4): the host's APIs, the federation, the two accounts, the two roles,
// their grants and the impersonation, as `dormeto gcp connect` reads them.
func TestManagerSectionIsLoaded(t *testing.T) {
	m := Load().Manager
	if !reflect.DeepEqual(m.APIs, []string{"iam.googleapis.com", "iamcredentials.googleapis.com", "sts.googleapis.com",
		"cloudresourcemanager.googleapis.com", "cloudbilling.googleapis.com"}) {
		t.Fatalf("apis %v", m.APIs)
	}
	f := m.Federation
	if f.Pool != "dmt-{env}" || f.Provider != "aws-{account}" ||
		f.Condition != "assertion.arn.startsWith('arn:aws:sts::{account}:assumed-role/dmt-{env}-manager-')" {
		t.Fatalf("federation %+v", f)
	}
	// The mapping in the manifest's order: google.subject first.
	if !reflect.DeepEqual(f.Mapping, []Attribute{{"google.subject", "assertion.arn"},
		{"attribute.aws_role", "assertion.arn.extract('assumed-role/{role}/')"}}) {
		t.Fatalf("mapping %+v", f.Mapping)
	}
	if m.ServiceAccounts["discovery"] != "dmt-{env}-discovery" || m.ServiceAccounts["command"] != "dmt-{env}-command" {
		t.Fatalf("accounts %v", m.ServiceAccounts)
	}
	d, c := m.Roles["dormetoDiscovery"], m.Roles["dormetoCommand"]
	if d.Title != "Dormeto manager discovery" || len(d.Permissions) != 36 ||
		!reflect.DeepEqual(d.OrganizationPermissions, []string{"resourcemanager.folders.get", "resourcemanager.folders.list", "resourcemanager.organizations.get"}) {
		t.Fatalf("dormetoDiscovery %+v", d)
	}
	if c.Title != "Dormeto manager command" || len(c.Permissions) != 10 || len(c.OrganizationPermissions) != 0 {
		t.Fatalf("dormetoCommand %+v", c)
	}
	if !reflect.DeepEqual(m.Grants.Scopes, []ManagerGrant{{"discovery", "dormetoDiscovery", "scope"}}) ||
		!reflect.DeepEqual(m.Grants.RouterProjects, []ManagerGrant{{"command", "roles/run.invoker", "controller"},
			{"command", "roles/resourcemanager.tagUser", "tagValue"}, {"command", "dormetoCommand", "project"}}) {
		t.Fatalf("grants %+v", m.Grants)
	}
	i := m.Impersonation
	if i.Role != "roles/iam.workloadIdentityUser" ||
		i.PrincipalSet != "principalSet://iam.googleapis.com/projects/{hostNumber}/locations/global/workloadIdentityPools/dmt-{env}/attribute.aws_role/{awsRole}" ||
		!reflect.DeepEqual(i.Roles["discovery"], []string{"dmt-{env}-manager-discovery", "dmt-{env}-manager-api", "dmt-{env}-manager-savings"}) ||
		!reflect.DeepEqual(i.Roles["command"], []string{"dmt-{env}-manager-operations", "dmt-{env}-manager-api", "dmt-{env}-manager-fleet"}) {
		t.Fatalf("impersonation %+v", i)
	}
}

// connect and disconnect test each scope for its kind's steps only: StepNeeds are the permissions of the steps named.
func TestStepNeedsAreTheNamedStepsPermissions(t *testing.T) {
	if got := StepNeeds("connect", "folderBindings"); !reflect.DeepEqual(got, []string{"resourcemanager.folders.getIamPolicy", "resourcemanager.folders.setIamPolicy"}) {
		t.Fatalf("folderBindings %v", got)
	}
	got := StepNeeds("connect", "read", "projectBindings")
	if !slices.IsSorted(got) || !slices.Contains(got, "run.services.list") || !slices.Contains(got, "resourcemanager.projects.setIamPolicy") ||
		len(slices.Compact(slices.Clone(got))) != len(got) || slices.ContainsFunc(got, func(p string) bool { return strings.HasPrefix(p, "resourcemanager.folders.") }) {
		t.Fatalf("read and projectBindings %v", got)
	}
	if StepNeeds("nope", "read") != nil || len(StepNeeds("connect", "nope")) != 0 {
		t.Fatal("an unknown command or step needs something")
	}
}

// The install's number: a change of it says a router's upgrade needs the CLI (its access changes).
func TestInstallNumberIsLoaded(t *testing.T) {
	if got := Load().Install; got != 1 {
		t.Fatalf("install %d", got)
	}
	if _, err := parse([]byte(strings.Replace(string(raw), `"install": 1,`, "", 1))); err == nil || !strings.Contains(err.Error(), "install") {
		t.Fatalf("a manifest without install: %v", err)
	}
}

// The feature upgrades: no API, one custom role, granted on the router's two services, and nothing more for the operator.
func TestFeatureUpgradesGrantsItsRoleOnTheTwoServices(t *testing.T) {
	f, ok := Load().Features["upgrades"]
	if !ok || len(f.APIs) != 0 || len(f.Operator) != 0 || len(f.Roles) != 1 {
		t.Fatalf("upgrades %+v", f)
	}
	// The role's permissions are the router's to say (its calls): here, that it reads and updates services, and nothing
	// outside Cloud Run.
	got := f.Roles["dormetoRouterUpgrade"].Permissions
	if !slices.Contains(got, "run.services.get") || !slices.Contains(got, "run.services.update") ||
		slices.ContainsFunc(got, func(p string) bool { return !strings.HasPrefix(p, "run.") }) {
		t.Fatalf("permissions %v", got)
	}
	const role = "projects/{project}/roles/dormetoRouterUpgrade"
	if !reflect.DeepEqual(f.Router, []Grant{{Role: role, On: "controller"}, {Role: role, On: "waker"}}) {
		t.Fatalf("grants %+v", f.Router)
	}
	for _, command := range Commands() {
		if !reflect.DeepEqual(NeedsWith(command, []string{"upgrades"}), Needs(command)) {
			t.Errorf("upgrades adds permissions to %s", command)
		}
	}
	// What grants it is the base install's: the cloudRun step sets the policy of both services.
	for _, p := range []string{"run.services.getIamPolicy", "run.services.setIamPolicy"} {
		if !slices.Contains(StepNeeds("install-router", "cloudRun"), p) {
			t.Errorf("install-router's cloudRun lacks %s", p)
		}
	}
	if !slices.Contains(StepNeeds("install", "roles"), "iam.roles.create") {
		t.Error("install's roles lacks iam.roles.create")
	}
}

// A grant's target is one the install knows where to grant: any other is refused, not taken for the project.
func TestParseRefusesAGrantOnAnUnknownTarget(t *testing.T) {
	for _, on := range GrantTargets() {
		if _, err := parse([]byte(strings.Replace(string(raw), `"on": "waker"`, `"on": "`+on+`"`, 1))); err != nil {
			t.Errorf("%s: %v", on, err)
		}
	}
	if !slices.Contains(GrantTargets(), "waker") {
		t.Fatalf("targets %v", GrantTargets())
	}
	_, err := parse([]byte(strings.Replace(string(raw), `"on": "waker"`, `"on": "wakr"`, 1)))
	if err == nil || !strings.Contains(err.Error(), `"wakr"`) {
		t.Fatalf("got %v", err)
	}
}
