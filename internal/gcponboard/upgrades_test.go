package gcponboard

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Dormeto/cli/internal/gcp/access"
)

// The feature upgrades (`--with upgrades`, the Google Cloud router upgrade design's §4.1): a custom role granted to the
// router on its own two Cloud Run services, by the cloudRun step, so that it can update them when the manager asks.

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

// upgradesInstalled is a rig with the router installed from routerImage with the feature upgrades.
func upgradesInstalled(t *testing.T) *installRig {
	t.Helper()
	g := newRouterRig(t)
	if code, out := g.run(t, withUpgrades(withImage)); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	return g
}

func TestInstallWithUpgradesPlansTheRoleAndItsGrantOnEachService(t *testing.T) {
	g := newRouterRig(t)
	r := withUpgrades(withImage)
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
	g := newRouterRig(t)
	code, out := g.run(t, withUpgrades(withImage))
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "created dormetoRouterUpgrade",
		"  ✓ cloudRun: created "+controllerName+", granted roles/run.invoker on it, granted "+upgradeRole+" on it, created "+wakerName+
			" (invoker check off), granted "+upgradeRole+" on it\n"+
			"      IAM + roles/run.invoker to "+routerMember+" on controller "+controllerName+" (Dormeto)\n"+
			"      IAM + "+upgradeController+" (Dormeto)\n"+
			"      IAM + "+upgradeWaker+" (Dormeto)\n",
		"Installed router dmtr-europe-west1 in project dormeto-dev, version 0.34.0.\n")
	grant := Grant{Role: upgradeRole, Member: routerMember}
	if p := g.policyOf(t, controllerService); !has(p, grant) || !has(p, Grant{Role: "roles/run.invoker", Member: routerMember}) {
		t.Errorf("controller's policy %+v", p)
	}
	if p := g.policyOf(t, wakerService); !has(p, grant) || len(grantsOf(&p)) != 1 {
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
	if !slices.Equal(rec.Features, []string{"upgrades"}) || !listsResource(rec, "role", upgradeRole) || len(rec.Grants) != 9 ||
		!slices.Contains(rec.Grants, RecordGrant{Role: upgradeRole, Member: routerMember, On: "controller"}) ||
		!slices.Contains(rec.Grants, RecordGrant{Role: upgradeRole, Member: routerMember, On: "waker"}) ||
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

func TestInstallUpgradesOnARouterAlreadyThereAddsTheRoleAndTheTwoGrantsOnly(t *testing.T) {
	g := routerInstalled(t)
	mark := len(g.s.Calls())
	code, out := g.run(t, withUpgrades(withImage))
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "Plan for project dormeto-dev, router dmtr-europe-west1:\n"+
		upgradeRolePlan()+
		"  + grant "+upgradeController+"\n"+
		"  + grant "+upgradeWaker+"\n"+
		"  ~ record install/record in database dmtr-europe-west1\n",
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
	if p := g.policyOf(t, controllerService); !has(p, Grant{Role: "roles/run.invoker", Member: routerMember}) {
		t.Errorf("the invoker grant is gone: %+v", p)
	}
}

// A later run without --with keeps the feature: nothing to do, and nothing removed.
func TestInstallWithoutWithAfterUpgradesIsUpToDateAndKeepsThem(t *testing.T) {
	g := upgradesInstalled(t)
	before := len(g.s.Mutations())
	code, out := g.run(t, withImage)
	if code != 0 || !strings.Contains(out, "is up to date") || strings.Contains(out, "Plan for") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if len(g.s.Mutations()) != before {
		t.Fatal("mutating calls")
	}
	if rec := g.record(t); !slices.Equal(rec.Features, []string{"upgrades"}) || len(rec.Grants) != 9 {
		t.Fatalf("record %+v", rec)
	}
	if p := g.policyOf(t, wakerService); !has(p, Grant{Role: upgradeRole, Member: routerMember}) {
		t.Errorf("waker's policy %+v", p)
	}
}

// A grant removed by hand comes back at the next run, which names the feature no more than the record does.
func TestInstallGrantsAgainAnUpgradeGrantThatIsGone(t *testing.T) {
	g := upgradesInstalled(t)
	g.s.Lock()
	delete(g.s.Policies, wakerService)
	g.s.Unlock()
	code, out := g.run(t, withImage)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  + grant "+upgradeWaker+"\n", "  ✓ cloudRun: granted "+upgradeRole+" on "+wakerName+"\n")
	if strings.Contains(out, "+ grant "+upgradeController) {
		t.Fatalf("the controller's grant is planned again:\n%s", out)
	}
	if p := g.policyOf(t, wakerService); !has(p, Grant{Role: upgradeRole, Member: routerMember}) {
		t.Errorf("waker's policy %+v", p)
	}
}

// The access alone has no service to grant on: the role is created, the feature recorded, and the router's install grants.
func TestInstallUpgradesWithTheAccessOnlyGrantsWhenTheRouterIsInstalled(t *testing.T) {
	g := newRouterRig(t)
	code, out := g.run(t, withUpgrades(europe))
	if code != 0 || strings.Contains(out, "dormetoRouterUpgrade to ") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "created dormetoRouterUpgrade")
	if rec := g.record(t); !slices.Equal(rec.Features, []string{"upgrades"}) || len(rec.Grants) != 6 {
		t.Fatalf("record %+v", rec)
	}
	code, out = g.run(t, withImage)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  + grant "+upgradeController+"\n", "  + grant "+upgradeWaker+"\n")
	if rec := g.record(t); len(rec.Grants) != 9 {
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
	x := newRun(context.Background(), g.d, withImage)
	x.number = "1034397096264"
	rec := g.record(t)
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

// What grants the feature is install-router's cloudRun step, which the manifest lists: a caller who cannot set the
// services' policies is stopped before any change, on a router already installed too.
func TestInstallUpgradesWithoutTheServicesSetIamPolicyStopsBeforeAnyChange(t *testing.T) {
	g := routerInstalled(t)
	g.s.HoldsAll = false
	g.s.Held = map[string]bool{}
	for _, p := range append(access.Needs("install"), access.NeedsWith("install-router", []string{"upgrades"})...) {
		g.s.Held[p] = p != "run.services.setIamPolicy"
	}
	mark := len(g.s.Calls())
	code, out := g.run(t, withUpgrades(plain))
	if code != 1 || strings.Contains(out, "Plan for") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  ✗ install-router: missing run.services.setIamPolicy\nNothing was changed.\n")
	if c := g.changes(mark); len(c) != 0 {
		t.Fatalf("changes: %v", c)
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

func TestStatusSaysWhetherUpgradesFromTheManagerAreAllowed(t *testing.T) {
	g := upgradesInstalled(t)
	code, out := g.status(t, europeStatus)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  features upgrades\n", "  custom pages: off\n  upgrades: allowed from the manager\n",
		"  ✓ grant "+upgradeController+"\n", "  ✓ grant "+upgradeWaker+"\n")

	g.s.Lock()
	delete(g.s.Policies, wakerService)
	g.s.Unlock()
	code, out = g.status(t, europeStatus)
	if code != 1 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  upgrades: not allowed from the manager, a grant of the feature upgrades is missing (dormeto gcp routers install grants it again)\n",
		"  ✗ grant "+upgradeWaker+"\n")

	g = routerInstalled(t)
	code, out = g.status(t, europeStatus)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  upgrades: not allowed from the manager (dormeto gcp routers install --with upgrades allows them)\n")

	// The access alone has no router to upgrade: nothing is said of it.
	g = newInstallRig(t)
	if code, out := g.run(t, withUpgrades(europe)); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if _, out = g.status(t, europeStatus); strings.Contains(out, "  upgrades: ") {
		t.Fatalf("said of the access alone:\n%s", out)
	}
}
