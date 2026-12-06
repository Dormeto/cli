package gcponboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Dormeto/cli/internal/gcp/access"
	"github.com/Dormeto/cli/internal/gcp/gcptest"
)

// The feature upgrades (`--with upgrades`, the Google Cloud router upgrade design's §4.1): a custom role granted to the
// router on its own two Cloud Run services, by the cloudRun step, so that it can update them when the manager asks. Only a
// router of Dormeto's public image takes it (the router refuses to upgrade an image of --image: own-image), and the record
// has the feature only once both services hold its grant.

const (
	upgradeRole       = "projects/dormeto-dev/roles/dormetoRouterUpgrade"
	controllerService = "projects/dormeto-dev/locations/europe-west1/services/" + controllerName
	wakerService      = "projects/dormeto-dev/locations/europe-west1/services/" + wakerName
	upgradeController = upgradeRole + " to " + routerMember + " on controller " + controllerName
	upgradeWaker      = upgradeRole + " to " + routerMember + " on waker " + wakerName
)

// upgradePermissions are the role's, as the manifest lists them; upgradeRolePlan its line in the plan.
func upgradePermissions() []string {
	return access.Load().Features["upgrades"].Roles["dormetoRouterUpgrade"].Permissions
}

func upgradeRolePlan() string {
	return fmt.Sprintf(`  + role dormetoRouterUpgrade "Dormeto router upgrade" (%d permissions)`+"\n", len(upgradePermissions()))
}

func withUpgrades(r Request) Request {
	r.With = []string{"upgrades"}
	return r
}

// publicInstalled is a rig with the router installed from Dormeto's public image at the CLI's default version.
func publicInstalled(t *testing.T) *installRig {
	t.Helper()
	g := publicRig(t, embeddedRouterVersion())
	if code, out := g.run(t, plain); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	return g
}

// upgradesInstalled is a rig with the router installed from Dormeto's public image with the feature upgrades.
func upgradesInstalled(t *testing.T) *installRig {
	t.Helper()
	g := publicRig(t, embeddedRouterVersion())
	if code, out := g.run(t, withUpgrades(plain)); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	return g
}

var upgradeGrant = Grant{Role: upgradeRole, Member: routerMember}

// hasUpgrades tells whether the record has the feature and its two grants.
func hasUpgrades(rec Record) bool {
	return slices.Equal(rec.Features, []string{"upgrades"}) &&
		slices.Contains(rec.Grants, RecordGrant{Role: upgradeRole, Member: routerMember, On: "controller"}) &&
		slices.Contains(rec.Grants, RecordGrant{Role: upgradeRole, Member: routerMember, On: "waker"})
}

func TestInstallWithUpgradesPlansTheRoleAndItsGrantOnEachService(t *testing.T) {
	g := publicRig(t, embeddedRouterVersion())
	r := withUpgrades(plain)
	r.Yes, r.DryRun = false, true
	code, out := g.run(t, r)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, upgradeRolePlan(),
		"  + grant roles/run.invoker to "+routerMember+" on controller "+controllerName+"\n"+
			"  + grant "+upgradeController+"\n"+
			"  + service "+wakerName+" (image ",
		"CPU during requests only, as "+routerSA+")\n"+
			"  + grant "+upgradeWaker+"\n"+
			"  + network endpoint group ")
	if strings.Contains(out, "dormetoRouterUpgrade to "+routerMember+" on the project") {
		t.Fatalf("the role is granted on the project:\n%s", out)
	}
	if m := g.s.Mutations(); len(m) != 0 {
		t.Fatalf("mutating calls: %+v", m)
	}
}

func TestInstallWithUpgradesGrantsOnBothServicesAndRecordsTheFeature(t *testing.T) {
	def := embeddedRouterVersion()
	g := publicRig(t, def)
	code, out := g.run(t, withUpgrades(plain))
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "created dormetoRouterUpgrade",
		"  ✓ cloudRun: created "+controllerName+", granted roles/run.invoker on it, granted "+upgradeRole+" on it, created "+wakerName+
			" (invoker check off), granted "+upgradeRole+" on it\n"+
			"      IAM + roles/run.invoker to "+routerMember+" on controller "+controllerName+" (Dormeto)\n"+
			"      IAM + "+upgradeController+" (Dormeto)\n"+
			"      IAM + "+upgradeWaker+" (Dormeto)\n",
		"Installed router dmtr-europe-west1 in project dormeto-dev, version "+def+".\n")
	if p := g.policyOf(t, controllerService); !has(p, upgradeGrant) || !has(p, Grant{Role: "roles/run.invoker", Member: routerMember}) {
		t.Errorf("controller's policy %+v", p)
	}
	if p := g.policyOf(t, wakerService); !has(p, upgradeGrant) || len(grantsOf(&p)) != 1 {
		t.Errorf("waker's policy %+v", p)
	}
	if p := g.projectPolicy(t); slices.ContainsFunc(grantsOf(&p), func(x Grant) bool { return x.Role == upgradeRole }) {
		t.Errorf("the role is granted on the project: %+v", p)
	}
	role := g.s.Roles["dormetoRouterUpgrade"]
	if role == nil || len(role.Permissions) < 2 || !slices.Equal(role.Permissions, upgradePermissions()) {
		t.Fatalf("role %+v", role)
	}
	rec := g.record(t)
	if !hasUpgrades(rec) || rec.Digest != digestOf(def) || !listsResource(rec, "role", upgradeRole) || len(rec.Grants) != 9 ||
		!slices.Contains(rec.Grants, RecordGrant{Role: "roles/run.invoker", Member: routerMember, On: "controller"}) {
		t.Fatalf("record %+v", rec)
	}
}

// Without the feature the waker has no grant: its policy is not even read, and the record is the base one.
func TestInstallWithoutUpgradesReadsNoPolicyOfTheWaker(t *testing.T) {
	g := routerInstalled(t)
	if code, out := g.run(t, withImage); code != 0 || !strings.Contains(out, "is up to date") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if calls := g.s.CallsTo(wakerName + ":getIamPolicy"); len(calls) != 0 {
		t.Fatalf("%+v", calls)
	}
	rec := g.record(t)
	if len(rec.Features) != 0 || len(rec.Grants) != 7 || slices.ContainsFunc(rec.Grants, func(r RecordGrant) bool { return r.On == "waker" }) {
		t.Fatalf("record %+v", rec)
	}
}

const upgradesOnlyPlan = "  + grant " + upgradeController + "\n" +
	"  + grant " + upgradeWaker + "\n" +
	"  ~ record install/record in database dmtr-europe-west1\n"

// A router of Dormeto's image at the CLI's version gains the feature with one run: the role and the two grants, and
// nothing else.
func TestInstallUpgradesOnARouterAlreadyThereAddsTheRoleAndTheTwoGrantsOnly(t *testing.T) {
	g := publicInstalled(t)
	mark := len(g.s.Calls())
	code, out := g.run(t, withUpgrades(plain))
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "Plan for project dormeto-dev, router dmtr-europe-west1:\n"+upgradeRolePlan()+upgradesOnlyPlan,
		"  ✓ cloudRun: granted "+upgradeRole+" on "+controllerName+", granted "+upgradeRole+" on "+wakerName+"\n")
	want := []string{
		"POST iam.googleapis.com/v1/projects/dormeto-dev/roles",
		"POST run.googleapis.com" + servicesPath + controllerName + ":setIamPolicy",
		"POST run.googleapis.com" + servicesPath + wakerName + ":setIamPolicy",
	}
	got := slices.DeleteFunc(g.changes(mark), func(c string) bool { return strings.Contains(c, "firestore.googleapis.com") })
	if !slices.Equal(got, want) {
		t.Fatalf("changes:\n%s", strings.Join(got, "\n"))
	}
	if p := g.policyOf(t, controllerService); !has(p, Grant{Role: "roles/run.invoker", Member: routerMember}) || !has(p, upgradeGrant) {
		t.Errorf("controller's policy: %+v", p)
	}
	if rec := g.record(t); !hasUpgrades(rec) || len(rec.Grants) != 9 {
		t.Fatalf("record %+v", rec)
	}
}

// An older router of Dormeto's image is upgraded to the CLI's version by the run that adds the feature, as by any install.
func TestInstallUpgradesOnAnOlderRouterAlsoUpgradesItToTheDefaultVersion(t *testing.T) {
	def := embeddedRouterVersion()
	const older = "0.36.0"
	g := publicRig(t, older, def)
	r := plain
	r.Version = older
	if code, out := g.run(t, r); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	code, out := g.run(t, withUpgrades(plain))
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, upgradeRolePlan(),
		"  ~ service "+controllerName+": image "+deployedOf(def)+", environment DMT_VERSION\n"+
			"  + grant "+upgradeController+"\n"+
			"  ~ service "+wakerName+": image "+deployedOf(def)+", environment DMT_VERSION\n"+
			"  + grant "+upgradeWaker+"\n",
		"  ✓ cloudRun: updated "+controllerName+", granted "+upgradeRole+" on it, updated "+wakerName+", granted "+upgradeRole+" on it\n")
	if rec := g.record(t); !hasUpgrades(rec) || rec.RouterVersion != def {
		t.Fatalf("record %+v", rec)
	}
}

func TestInstallUpgradesDryRunOnARouterAlreadyThereChangesNothing(t *testing.T) {
	g := publicInstalled(t)
	before := g.record(t)
	mark := len(g.s.Calls())
	r := withUpgrades(plain)
	r.Yes, r.DryRun = false, true
	code, out := g.run(t, r)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, upgradeRolePlan()+upgradesOnlyPlan)
	if c := g.changes(mark); len(c) != 0 {
		t.Fatalf("changes: %v", c)
	}
	if rec := g.record(t); len(rec.Features) != 0 || len(rec.Grants) != len(before.Grants) {
		t.Fatalf("record %+v", rec)
	}
}

// A later run without --with keeps the feature: nothing to do, and nothing removed.
func TestInstallWithoutWithAfterUpgradesIsUpToDateAndKeepsThem(t *testing.T) {
	g := upgradesInstalled(t)
	before := len(g.s.Mutations())
	code, out := g.run(t, plain)
	if code != 0 || !strings.Contains(out, "is up to date") || strings.Contains(out, "Plan for") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if len(g.s.Mutations()) != before {
		t.Fatal("mutating calls")
	}
	if rec := g.record(t); !hasUpgrades(rec) || len(rec.Grants) != 9 {
		t.Fatalf("record %+v", rec)
	}
	if p := g.policyOf(t, wakerService); !has(p, upgradeGrant) {
		t.Errorf("waker's policy %+v", p)
	}
}

// A grant removed by hand comes back at the next run, which names the feature no more than the record does.
func TestInstallGrantsAgainAnUpgradeGrantThatIsGone(t *testing.T) {
	g := upgradesInstalled(t)
	g.s.Lock()
	delete(g.s.Policies, wakerService)
	g.s.Unlock()
	code, out := g.run(t, plain)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  + grant "+upgradeWaker+"\n", "  ✓ cloudRun: granted "+upgradeRole+" on "+wakerName+"\n")
	if strings.Contains(out, "+ grant "+upgradeController) {
		t.Fatalf("the controller's grant is planned again:\n%s", out)
	}
	if p := g.policyOf(t, wakerService); !has(p, upgradeGrant) {
		t.Errorf("waker's policy %+v", p)
	}
}

// The customer's own bindings on the two services stay: the binds add to the policy as read.
func TestInstallUpgradesKeepsTheCustomersBindingsOnBothServices(t *testing.T) {
	g := publicInstalled(t)
	theirs := Grant{Role: "roles/run.invoker", Member: "user:someone@example.com"}
	for _, rp := range []ResourcePolicy{RunPolicy("dormeto-dev", "europe-west1", controllerName), RunPolicy("dormeto-dev", "europe-west1", wakerName)} {
		if _, err := Update(context.Background(), g.d.Google, rp, func(p *Policy) error { Add(p, theirs); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if code, out := g.run(t, withUpgrades(plain)); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, name := range []string{controllerService, wakerService} {
		if p := g.policyOf(t, name); !has(p, theirs) || !has(p, upgradeGrant) {
			t.Errorf("%s: %+v", name, p)
		}
	}
	if p := g.policyOf(t, controllerService); !has(p, Grant{Role: "roles/run.invoker", Member: routerMember}) {
		t.Errorf("the router's invoker grant is gone: %+v", p)
	}
	if rec := g.record(t); slices.ContainsFunc(rec.Grants, func(r RecordGrant) bool { return r.Member == theirs.Member }) {
		t.Errorf("their binding is recorded as the router's: %+v", rec.Grants)
	}
}

// The feature comes with the router: the access alone has no service to grant on, so it installs nothing of the feature,
// records nothing of it and says so. The run that installs the router with --with upgrades installs it.
func TestInstallUpgradesWithTheAccessOnlyInstallsNothingOfItAndSaysSo(t *testing.T) {
	def := embeddedRouterVersion()
	g := publicRig(t, def)
	code, out := g.run(t, withUpgrades(europe))
	if code != 0 || strings.Contains(out, "dormetoRouterUpgrade") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  ! the feature upgrades comes with the router, which the access alone does not install: nothing of it is installed. Give --with upgrades when you install the router (dormeto gcp routers install --version "+def+" --with upgrades)\n")
	g.s.Lock()
	role := g.s.Roles["dormetoRouterUpgrade"]
	g.s.Unlock()
	if rec := g.record(t); len(rec.Features) != 0 || len(rec.Grants) != 6 || role != nil {
		t.Fatalf("role %+v, record %+v", role, rec)
	}
	r := withUpgrades(plain)
	r.Version = def
	if code, out = g.run(t, r); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, upgradeRolePlan(), "  + grant "+upgradeController+"\n", "  + grant "+upgradeWaker+"\n")
	if rec := g.record(t); !hasUpgrades(rec) || len(rec.Grants) != 9 {
		t.Fatalf("record %+v", rec)
	}
}

// The router refuses to upgrade an image of --image (own-image): the feature there would be a grant nothing uses. The
// run stops before any change and says the two ways out.
func TestInstallUpgradesWithAnImageOfTheCustomersOwnStopsBeforeAnyChange(t *testing.T) {
	def := embeddedRouterVersion()
	const want = "--with upgrades: upgrades from the manager need Dormeto's image, and router dmtr-europe-west1 runs an image of your own (" + routerImage +
		"), which the router refuses to upgrade. Run again without --with upgrades, or install Dormeto's image: dormeto gcp routers install --version "
	for name, c := range map[string]struct {
		rig func(*testing.T) *installRig
		r   Request
	}{
		"--image given":      {newRouterRig, withUpgrades(withImage)},
		"the recorded image": {routerInstalled, withUpgrades(plain)},
	} {
		t.Run(name, func(t *testing.T) {
			g := c.rig(t)
			mark := len(g.s.Calls())
			code, out := g.run(t, c.r)
			if code != 2 || strings.Contains(out, "Plan for") {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			contains(t, out, want+def+" --with upgrades.\nNothing was changed.\n")
			if ch := g.changes(mark); len(ch) != 0 {
				t.Fatalf("changes: %v", ch)
			}
		})
	}
}

// A router that has the feature and would move to an image of the customer's own: the feature would be left unusable.
func TestInstallAnImageOfTheCustomersOwnOnARouterWithUpgradesStopsBeforeAnyChange(t *testing.T) {
	g := upgradesInstalled(t)
	mark := len(g.s.Calls())
	code, out := g.run(t, withImage)
	if code != 2 || strings.Contains(out, "Plan for") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "--image: router dmtr-europe-west1 has the feature upgrades, which needs Dormeto's image: with an image of your own ("+routerImage+
		") the router refuses to upgrade itself, and the feature's role and grants would be left unused. Keep Dormeto's image (run without --image), or uninstall the router (dormeto gcp routers uninstall) and install it again with --image.\nNothing was changed.\n")
	if ch := g.changes(mark); len(ch) != 0 {
		t.Fatalf("changes: %v", ch)
	}
	if rec := g.record(t); rec.Digest == "" || !hasUpgrades(rec) {
		t.Fatalf("record %+v", rec)
	}
}

// A record with the feature and an image of the customer's own (written by a CLI before this rule): every run stops and
// says the two ways out.
func TestInstallOnARecordWithUpgradesAndAnImageOfTheCustomersOwnStops(t *testing.T) {
	g := upgradesInstalled(t)
	rec := g.record(t)
	rec.Image, rec.RouterVersion, rec.Digest = routerImage, "0.34.0", ""
	g.writeRecord(t, rec)
	mark := len(g.s.Calls())
	code, out := g.run(t, plain)
	if code != 2 || strings.Contains(out, "Plan for") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "router dmtr-europe-west1 has the feature upgrades, which needs Dormeto's image, and runs an image of your own ("+routerImage+
		"): the router refuses to upgrade itself, and the feature's role and grants are left unused. Install Dormeto's image (dormeto gcp routers install --version "+
		embeddedRouterVersion()+"), or uninstall the router (dormeto gcp routers uninstall) and install it again without the feature.\nNothing was changed.\n")
	if ch := g.changes(mark); len(ch) != 0 {
		t.Fatalf("changes: %v", ch)
	}
}

// The record has the feature only once both services hold its grant: the router reads the record's features. A cloudRun
// step stopped between the two leaves it out, a run without --with then plans nothing of it, and the same command again
// finishes the grants and records it.
func TestInstallUpgradesStoppedAfterTheControllersGrantRecordsTheFeatureOnlyOnceTheRerunGrantsTheWakers(t *testing.T) {
	g := publicInstalled(t)
	g.s.Refuse(gcptest.Refusal{Method: http.MethodPost, Host: "run.googleapis.com", Path: servicesPath + wakerName + ":setIamPolicy", Times: 1,
		Code: 403, Status: "PERMISSION_DENIED", Message: "Permission 'run.services.setIamPolicy' denied"})
	code, out := g.run(t, withUpgrades(plain))
	if code != 1 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  ✗ cloudRun: ", "      IAM + "+upgradeController+" (Dormeto)\n", "Done: roles. Not done: cloudRun, record. Run the same command again to continue.\n")
	if p := g.policyOf(t, controllerService); !has(p, upgradeGrant) {
		t.Fatalf("controller's policy %+v", p)
	}
	if p := g.policyOf(t, wakerService); has(p, upgradeGrant) {
		t.Fatalf("waker's policy %+v", p)
	}
	rec := g.record(t)
	if len(rec.Features) != 0 || !slices.Contains(rec.Grants, RecordGrant{Role: upgradeRole, Member: routerMember, On: "controller"}) {
		t.Fatalf("record %+v", rec)
	}

	// Without --with, the next run is of a router without the feature.
	code, out = g.run(t, plain)
	if code != 0 || strings.Contains(out, "+ grant") || strings.Contains(out, "+ role") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if rec := g.record(t); len(rec.Features) != 0 {
		t.Fatalf("record %+v", rec)
	}

	code, out = g.run(t, withUpgrades(plain))
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  + grant "+upgradeWaker+"\n", "  ✓ cloudRun: granted "+upgradeRole+" on "+wakerName+"\n")
	if strings.Contains(out, "+ grant "+upgradeController) || strings.Contains(out, "+ role") {
		t.Fatalf("planned again:\n%s", out)
	}
	if rec := g.record(t); !hasUpgrades(rec) || len(rec.Grants) != 9 {
		t.Fatalf("record %+v", rec)
	}
}

// Both grants there and the record without the feature (a run stopped right after the binds): the same command again
// only records it.
func TestInstallUpgradesWithBothGrantsThereOnlyRecordsTheFeature(t *testing.T) {
	g := upgradesInstalled(t)
	rec := g.record(t)
	rec.Features = nil
	g.writeRecord(t, rec)
	mark := len(g.s.Calls())
	code, out := g.run(t, withUpgrades(plain))
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "Plan for project dormeto-dev, router dmtr-europe-west1:\n  ~ record install/record in database dmtr-europe-west1\n")
	if ch := slices.DeleteFunc(g.changes(mark), func(c string) bool { return strings.Contains(c, "firestore.googleapis.com") }); len(ch) != 0 {
		t.Fatalf("changes: %v", ch)
	}
	if rec := g.record(t); !hasUpgrades(rec) {
		t.Fatalf("record %+v", rec)
	}
}

// A role Google refuses to create stops the run at the roles step with nothing of the feature in the record: the runs
// after it, without --with, do not plan the role and are not blocked by it.
func TestInstallUpgradesWhoseRoleIsRefusedDoesNotBlockTheRunsWithoutIt(t *testing.T) {
	g := publicInstalled(t)
	g.s.Refuse(gcptest.Refusal{Method: http.MethodPost, Host: "iam.googleapis.com", Path: "/v1/projects/dormeto-dev/roles", Code: 400,
		Status: "FAILED_PRECONDITION", Message: "You can't create a role with role_id (dormetoRouterUpgrade) where there is an existing role with that role_id in a deleted state."})
	code, out := g.run(t, withUpgrades(plain))
	if code != 1 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  ✗ roles: ", "Not done: roles, cloudRun, record.")
	if rec := g.record(t); len(rec.Features) != 0 {
		t.Fatalf("record %+v", rec)
	}
	for _, name := range []string{controllerService, wakerService} {
		if p := g.policyOf(t, name); has(p, upgradeGrant) {
			t.Fatalf("%s: %+v", name, p)
		}
	}
	mark := len(g.s.Calls())
	code, out = g.run(t, plain)
	if code != 0 || strings.Contains(out, "dormetoRouterUpgrade") || strings.Contains(out, "✗") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if posts := slices.DeleteFunc(g.changes(mark), func(c string) bool { return !strings.Contains(c, "/roles") }); len(posts) != 0 {
		t.Fatalf("the role is asked again: %v", posts)
	}
	if rec := g.record(t); len(rec.Features) != 0 || rec.Running != "" {
		t.Fatalf("record %+v", rec)
	}
}

// The verification reads the policy of both services for every grant on them.
func TestVerifyNamesTheUpgradeGrantsThatAreMissing(t *testing.T) {
	g := upgradesInstalled(t)
	g.s.Lock()
	delete(g.s.Policies, controllerService)
	delete(g.s.Policies, wakerService)
	g.s.Unlock()
	rec := g.record(t)
	x := newRun(context.Background(), g.d, plain)
	x.number, x.image, x.version, x.digest = "1034397096264", rec.Image, rec.RouterVersion, rec.Digest
	p := g.projectPolicy(t)
	x.rec, x.start, x.features = &rec, &p, rec.Features
	_, err := x.verify()
	if err == nil {
		t.Fatal("verified")
	}
	contains(t, err.Error(), "controller "+controllerName+" lacks the grant of roles/run.invoker to "+routerMember,
		"controller "+controllerName+" lacks the grant of "+upgradeRole+" to "+routerMember,
		"waker "+wakerName+" lacks the grant of "+upgradeRole+" to "+routerMember)
}

// What the feature needs of the caller is the manifest's: install's roles step creates the role, install-router's cloudRun
// step sets the services' policies. A caller lacking either is stopped before any change, on the public image's path too
// (no --version, no --image: the record says the run installs the router).
func TestInstallUpgradesWithoutAPermissionItNeedsStopsBeforeAnyChange(t *testing.T) {
	for lacking, want := range map[string]string{
		"run.services.setIamPolicy": "  ✗ install-router: missing run.services.setIamPolicy\nNothing was changed.\n",
		"iam.roles.create":          "  ✗ install: missing iam.roles.create\nNothing was changed.\n",
	} {
		t.Run(lacking, func(t *testing.T) {
			g := publicInstalled(t)
			g.s.HoldsAll = false
			g.s.Held = map[string]bool{}
			for _, p := range append(access.NeedsWith("install", []string{"upgrades"}), access.NeedsWithout("install-router", []string{"upgrades"}, imageStep)...) {
				g.s.Held[p] = p != lacking
			}
			mark := len(g.s.Calls())
			code, out := g.run(t, withUpgrades(plain))
			if code != 1 || strings.Contains(out, "Plan for") {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			contains(t, out, want)
			if c := g.changes(mark); len(c) != 0 {
				t.Fatalf("changes: %v", c)
			}
		})
	}
}

// The role bound to the router's account on the project would let it update every service of the project: it is not one
// of the router's grants, which are on its two services, and the next run shows it as someone else's.
func TestInstallShowsTheUpgradeRoleGrantedOnTheProjectAsNotDormetos(t *testing.T) {
	g := upgradesInstalled(t)
	if _, err := Update(context.Background(), g.d.Google, ProjectPolicy("dormeto-dev"), func(p *Policy) error { Add(p, upgradeGrant); return nil }); err != nil {
		t.Fatal(err)
	}
	_, out := g.run(t, plain)
	contains(t, out, "IAM changes since the last run, not Dormeto's:\n  + "+upgradeRole+" to "+routerMember+" on the project (not a Google service agent: not recorded)\n")
}

// The fake refuses, as Google does, a policy that binds a custom role of the project that does not exist.
func TestFakeRefusesABindingOfACustomRoleThatDoesNotExist(t *testing.T) {
	g := publicInstalled(t)
	for _, rp := range []ResourcePolicy{RunPolicy("dormeto-dev", "europe-west1", wakerName), ProjectPolicy("dormeto-dev")} {
		_, err := Update(context.Background(), g.d.Google, rp, func(p *Policy) error {
			Add(p, Grant{Role: "projects/dormeto-dev/roles/dormetoNope", Member: routerMember})
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "dormetoNope") {
			t.Fatalf("%s: %v", rp.Get, err)
		}
	}
}

func TestUninstallPlanNamesTheUpgradeGrantsThatGoWithTheServices(t *testing.T) {
	g := upgradesInstalled(t)
	code, out := g.uninstall(t, Request{Project: "dormeto-dev", Region: "europe-west1", DryRun: true})
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  - service "+wakerName+"\n"+
		"  - grant "+upgradeWaker+" (goes with it)\n"+
		"  - service "+controllerName+"\n"+
		"  - grant roles/run.invoker to "+routerMember+" on controller "+controllerName+" (goes with it)\n"+
		"  - grant "+upgradeController+" (goes with it)\n",
		"  = role dormetoRouterUpgrade: left in place (--delete-roles deletes it)\n")
}

func TestUninstallRemovesTheUpgradeGrantsAndKeepsTheRoleWithoutDeleteRoles(t *testing.T) {
	g := upgradesInstalled(t)
	code, out := g.uninstall(t, uninstallEurope)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  ✓ cloudRun: removed service "+wakerName+", removed service "+controllerName+"\n"+
		"      IAM - "+upgradeWaker+" (Dormeto)\n"+
		"      IAM - roles/run.invoker to "+routerMember+" on controller "+controllerName+" (Dormeto)\n"+
		"      IAM - "+upgradeController+" (Dormeto)\n",
		"  role dormetoRouterUpgrade\n")
	g.s.Lock()
	_, controller := g.s.Policies[controllerService]
	_, waker := g.s.Policies[wakerService]
	role := g.s.Roles["dormetoRouterUpgrade"]
	g.s.Unlock()
	if controller || waker {
		t.Fatal("a service's policy is left")
	}
	if role == nil || role.Deleted {
		t.Fatalf("role %+v", role)
	}
}

func TestUninstallDeleteRolesDeletesTheUpgradeRole(t *testing.T) {
	g := upgradesInstalled(t)
	code, out := g.uninstall(t, deletingRouterRoles(uninstallEurope))
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  - role dormetoRouterUpgrade\n")
	g.s.Lock()
	defer g.s.Unlock()
	if role := g.s.Roles["dormetoRouterUpgrade"]; role == nil || !role.Deleted {
		t.Fatalf("role %+v", role)
	}
}

// statusUpgrades is the verdict of `routers show --json` for the one router.
func (g *installRig) statusUpgrades(t *testing.T) bool {
	t.Helper()
	r := europeStatus
	r.JSON = true
	_, js := g.status(t, r)
	var rep struct {
		Routers []struct {
			Upgrades *bool `json:"upgrades"`
		} `json:"routers"`
	}
	if err := json.Unmarshal([]byte(js), &rep); err != nil || len(rep.Routers) != 1 || rep.Routers[0].Upgrades == nil {
		t.Fatalf("%v in:\n%s", err, js)
	}
	return *rep.Routers[0].Upgrades
}

// `routers show` says no more than is known: allowed only for a router of Dormeto's image that has the upgrade action,
// the feature in its record and its grant read on both services.
func TestStatusSaysWhetherUpgradesFromTheManagerAreAllowed(t *testing.T) {
	const line = "  custom pages: off\n  upgrades: "
	allowed := func(t *testing.T) *installRig {
		g := upgradesInstalled(t)
		g.atPublicVersion(t, firstUpgradeRouter)
		return g
	}
	t.Run("allowed", func(t *testing.T) {
		g := allowed(t)
		code, out := g.status(t, europeStatus)
		if code != 0 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		contains(t, out, "  features upgrades\n", line+"allowed from the manager\n", "  ✓ grant "+upgradeController+"\n", "  ✓ grant "+upgradeWaker+"\n")
		if !g.statusUpgrades(t) {
			t.Fatal("upgrades false")
		}
	})
	t.Run("a router too old for the action", func(t *testing.T) {
		g := upgradesInstalled(t)
		g.atPublicVersion(t, "0.44.9")
		code, out := g.status(t, europeStatus)
		if code != 0 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		contains(t, out, line+"not yet from the manager, router 0.44.9 is too old for them (router "+firstUpgradeRouter+" is the first that takes them): dormeto gcp routers install upgrades it\n")
		if g.statusUpgrades(t) {
			t.Fatal("upgrades true")
		}
	})
	t.Run("a grant missing", func(t *testing.T) {
		g := allowed(t)
		g.s.Lock()
		delete(g.s.Policies, wakerService)
		g.s.Unlock()
		code, out := g.status(t, europeStatus)
		if code != 1 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		contains(t, out, line+"not allowed from the manager, a grant of the feature upgrades is missing (dormeto gcp routers install grants it again)\n",
			"  ✗ grant "+upgradeWaker+"\n")
		if g.statusUpgrades(t) {
			t.Fatal("upgrades true")
		}
	})
	t.Run("a policy not read", func(t *testing.T) {
		g := allowed(t)
		g.s.Refuse(gcptest.Refusal{Method: http.MethodGet, Host: "run.googleapis.com", Path: servicesPath + wakerName + ":getIamPolicy",
			Code: 403, Status: "PERMISSION_DENIED", Message: "Permission 'run.services.getIamPolicy' denied"})
		code, out := g.status(t, europeStatus)
		if code != 1 || strings.Contains(out, "is missing") {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		contains(t, out, line+"not known, the policy of waker "+wakerName+" could not be read\n")
		if g.statusUpgrades(t) {
			t.Fatal("upgrades true")
		}
	})
	t.Run("without the feature", func(t *testing.T) {
		g := publicInstalled(t)
		code, out := g.status(t, europeStatus)
		if code != 0 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		contains(t, out, line+"not allowed from the manager (dormeto gcp routers install --with upgrades allows them)\n")
		if g.statusUpgrades(t) {
			t.Fatal("upgrades true")
		}
	})
	t.Run("an image of the customer's own", func(t *testing.T) {
		g := routerInstalled(t)
		code, out := g.status(t, europeStatus)
		if code != 0 || strings.Contains(out, "--with upgrades") {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		contains(t, out, line+"not from the manager, this router runs your own image\n")
		if g.statusUpgrades(t) {
			t.Fatal("upgrades true")
		}
	})
	t.Run("the access alone", func(t *testing.T) {
		g := newInstallRig(t)
		if code, out := g.run(t, europe); code != 0 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		if _, out := g.status(t, europeStatus); strings.Contains(out, "  upgrades: ") {
			t.Fatalf("said of the access alone:\n%s", out)
		}
		if g.statusUpgrades(t) {
			t.Fatal("upgrades true")
		}
	})
}

// The verdict takes a grant for the feature's only by its role, its target and the router's own account.
func TestUpgradesVerdictMatchesTheGrantsByRoleTargetAndMember(t *testing.T) {
	rec := Record{Image: publicImage(firstUpgradeRouter), RouterVersion: firstUpgradeRouter, Digest: digestOf(firstUpgradeRouter), Features: []string{"upgrades"}}
	grant := func(role, member, on string) GrantStatus {
		return GrantStatus{RecordGrant: RecordGrant{Role: role, Member: member, On: on}, Present: true}
	}
	good := []GrantStatus{grant(upgradeRole, routerMember, "controller"), grant(upgradeRole, routerMember, "waker")}
	if ok, words := upgradesVerdict("dormeto-dev", RouterStatus{Region: "europe-west1", Record: &rec, Grants: good}); !ok || words != "allowed from the manager" {
		t.Fatalf("%v %q", ok, words)
	}
	for name, grants := range map[string][]GrantStatus{
		"another member":  {good[0], grant(upgradeRole, "serviceAccount:other@dormeto-dev.iam.gserviceaccount.com", "waker")},
		"another target":  {good[0], grant(upgradeRole, routerMember, "project")},
		"another role":    {good[0], grant("roles/run.invoker", routerMember, "waker")},
		"another project": {good[0], grant("projects/other/roles/dormetoRouterUpgrade", routerMember, "waker")},
	} {
		if ok, words := upgradesVerdict("dormeto-dev", RouterStatus{Region: "europe-west1", Record: &rec, Grants: grants}); ok || !strings.Contains(words, "is missing") {
			t.Errorf("%s: %v %q", name, ok, words)
		}
	}
}
