package main

// `dormeto gcp routers upgrade`: `dormeto aws routers upgrade`'s run, the manager found as gcp connect finds it.

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/spf13/cobra"

	"github.com/Dormeto/cli/internal/fleet"
)

// gcpUpgradeRan runs a command line on the gcp commands against a fake manager API.
func gcpUpgradeRan(t *testing.T, api *fakeAPI, tune func(*fleetDeps), args ...string) fleetRan {
	t.Helper()
	out := fleetRan{api: api}
	deps := fakeFleetDeps(t, &out, "eu-west-3", tune)
	root := &cobra.Command{Use: "dormeto", SilenceUsage: true}
	root.AddCommand(newGcp(gcpRuns{}, deps, "1.2.3"))
	var o, e bytes.Buffer
	root.SetOut(&o)
	root.SetErr(&e)
	root.SetIn(strings.NewReader(""))
	out.exit = execute(root, args...)
	out.stdout, out.stderr = o.String(), e.String()
	return out
}

func TestGcpRoutersUpgradeFindsTheManagerAndStartsTheUpgradeThere(t *testing.T) {
	api := &fakeAPI{routers: verdictUpgradeRouters}
	r := gcpUpgradeRan(t, api, nil, "gcp", "routers", "upgrade", "dmtr-can-europe-west1", "--env", "dev", "--manager-region", "eu-west-1", "--profile", "ops", "--yes")
	t.Logf("\n%s", r.stdout)
	if r.exit != 0 || r.profile != "ops" || len(r.located) != 1 || r.located[0] != "dev/eu-west-1" {
		t.Fatalf("exit %d, profile %q, located %v, stderr %q", r.exit, r.profile, r.located, r.stderr)
	}
	if len(api.posted) != 1 || api.posted[0] != `{"router":"dmtr-can-europe-west1","type":"upgrade-router"}` {
		t.Fatalf("posted %v", api.posted)
	}
	for _, want := range []string{"1 router to upgrade to 0.45.0", "… dmtr-can-europe-west1 upgrading (operation op-dmtr-can-europe-west1)", "✓ dmtr-can-europe-west1 0.44.0 → 0.45.0 in ", "1 upgraded"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout lacks %q", want)
		}
	}
}

// The same fleet without its AWS router: what `dormeto gcp routers upgrade` sees of verdictUpgradeRouters.
var googleOnlyRouters = strings.Replace(verdictUpgradeRouters, ` {"name":"r1","cloud":"aws","region":"eu-west-1","account":"1","source":"manager","version":"0.44.0"},
`, "", 1)

// Under gcp the command acts on the manager's Google Cloud routers only: --all and the filters never reach an AWS
// router, which is neither upgraded nor listed as skipped.
func TestGcpRoutersUpgradeNeverReachesAnAWSRouter(t *testing.T) {
	for _, c := range []struct {
		args   []string
		posted []string
	}{
		{[]string{"--all", "--yes", "--concurrency", "1"}, []string{`{"router":"dmtr-can-europe-west1","type":"upgrade-router"}`}},
		{[]string{"--all", "--dry-run"}, nil},
		{[]string{"--name", "*", "--yes"}, []string{`{"router":"dmtr-can-europe-west1","type":"upgrade-router"}`}},
		{[]string{"--name", "r*", "--yes"}, nil},
		{[]string{"--router-region", "eu-west-1", "--yes"}, nil},
		{[]string{"--project", "1", "--yes"}, nil},
	} {
		api := &fakeAPI{routers: verdictUpgradeRouters}
		r := gcpUpgradeRan(t, api, nil, append([]string{"gcp", "routers", "upgrade"}, c.args...)...)
		if r.exit != 0 || !slices.Equal(api.posted, c.posted) || strings.Contains(r.stdout+r.stderr, "r1") {
			t.Errorf("%v: exit %d, posted %v\n%s%s", c.args, r.exit, api.posted, r.stdout, r.stderr)
		}
	}
	api := &fakeAPI{routers: verdictUpgradeRouters}
	r := gcpUpgradeRan(t, api, nil, "gcp", "routers", "upgrade", "--all", "--dry-run")
	if !strings.Contains(r.stdout, "1 router to upgrade to 0.45.0") || !strings.Contains(r.stdout, "3 skipped") {
		t.Errorf("stdout %q", r.stdout)
	}
}

// Nor does it reach one by a tag its workloads carry, a row whose cloud is not exactly gcp, or an AWS row that carries a
// verdict; --json lists no such router either.
func TestGcpRoutersUpgradeReachesOnlyRowsWhoseCloudIsGcp(t *testing.T) {
	only := []string{`{"router":"dmtr-can-europe-west1","type":"upgrade-router"}`}
	for _, c := range []struct {
		args   []string
		posted []string
	}{
		{[]string{"--tag", "team=payments", "--yes"}, nil}, // only prod-eu, an AWS router, serves it
		{[]string{"--all", "--yes", "--concurrency", "1"}, only},
		{[]string{"--name", "*", "--yes"}, only},
		{[]string{"--project", "odd", "--yes"}, nil},
		{[]string{"--project", "1", "--yes"}, nil},
		{[]string{"--all", "--yes", "--json"}, only},
		{[]string{"--all", "--dry-run", "--json"}, nil},
	} {
		api := &fakeAPI{routers: oddUpgradeRouters}
		r := gcpUpgradeRan(t, api, nil, append([]string{"gcp", "routers", "upgrade"}, c.args...)...)
		if r.exit != 0 || !slices.Equal(api.posted, c.posted) {
			t.Errorf("%v: exit %d, posted %v\n%s%s", c.args, r.exit, api.posted, r.stdout, r.stderr)
		}
		for _, name := range []string{"prod-eu", "forged", "dmtr-odd-europe-west1"} {
			if strings.Contains(r.stdout+r.stderr, name) {
				t.Errorf("%v: %s is in the output\n%s%s", c.args, name, r.stdout, r.stderr)
			}
		}
	}
	api := &fakeAPI{routers: oddUpgradeRouters}
	r := gcpUpgradeRan(t, api, nil, "gcp", "routers", "upgrade", "--all", "--yes", "--json")
	var got struct {
		Upgraded []struct{ Router string }
		Skipped  []struct{ Router string }
	}
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || len(got.Upgraded) != 1 || got.Upgraded[0].Router != "dmtr-can-europe-west1" || len(got.Skipped) != 0 {
		t.Errorf("%v: %+v\n%s", err, got, r.stdout)
	}
	// named, each stops the run with what it is
	for name, want := range map[string]string{
		"forged":                "forged is an AWS router: dormeto aws routers upgrade forged\n",
		"dmtr-odd-europe-west1": "dmtr-odd-europe-west1 is not a Google Cloud router: its cloud is one this CLI does not know (\"GCP\")\n",
	} {
		api := &fakeAPI{routers: oddUpgradeRouters}
		r := gcpUpgradeRan(t, api, nil, "gcp", "routers", "upgrade", name, "dmtr-can-europe-west1", "--yes")
		if r.exit != 2 || len(api.posted) != 0 || r.stdout != "" || r.stderr != want {
			t.Errorf("%s: exit %d, posted %v, stdout %q, stderr %q", name, r.exit, api.posted, r.stdout, r.stderr)
		}
	}
}

// An AWS router named under gcp stops the command before anything starts, the Google Cloud routers named beside it
// included, with the command that upgrades it.
func TestGcpRoutersUpgradeOfANamedAWSRouterStopsWithTheAwsCommand(t *testing.T) {
	for _, args := range [][]string{{"r1", "--yes"}, {"dmtr-can-europe-west1", "r1", "--yes"}, {"r1", "--dry-run"}} {
		api := &fakeAPI{routers: verdictUpgradeRouters}
		r := gcpUpgradeRan(t, api, nil, append([]string{"gcp", "routers", "upgrade"}, args...)...)
		if r.exit != 2 || len(api.posted) != 0 || r.stdout != "" || r.stderr != "r1 is an AWS router: dormeto aws routers upgrade r1\n" {
			t.Errorf("%v: exit %d, posted %v, stdout %q, stderr %q", args, r.exit, api.posted, r.stdout, r.stderr)
		}
	}
	// a router of a manager that names no cloud is an AWS one
	api := &fakeAPI{routers: upgradeRouters}
	r := gcpUpgradeRan(t, api, nil, "gcp", "routers", "upgrade", "r2", "--yes")
	if r.exit != 2 || len(api.posted) != 0 || !strings.Contains(r.stderr, "dormeto aws routers upgrade r2") {
		t.Errorf("no cloud: exit %d, posted %v, stderr %q", r.exit, api.posted, r.stderr)
	}
	api = &fakeAPI{routers: upgradeRouters}
	r = gcpUpgradeRan(t, api, nil, "gcp", "routers", "upgrade", "--all", "--yes")
	if r.exit != 0 || len(api.posted) != 0 || !strings.Contains(r.stdout, "nothing to upgrade") {
		t.Errorf("no cloud, --all: exit %d, posted %v, stdout %q, stderr %q", r.exit, api.posted, r.stdout, r.stderr)
	}
}

// On Google Cloud routers both commands are one run: the same lines, the same routers and the same exit codes, for
// --all, a dry run, a named router the manager refuses, a failed operation and a bad command line.
func TestGcpRoutersUpgradeDoesWhatAwsRoutersUpgradeDoesOnGoogleCloudRouters(t *testing.T) {
	for _, c := range []struct {
		args    []string
		endWith string
		exit    int
		posted  int
	}{
		{[]string{"--all", "--yes"}, "", 0, 1},
		{[]string{"--all", "--dry-run"}, "", 0, 0},
		{[]string{"--all", "--yes", "--json"}, "", 0, 1},
		{[]string{"--all"}, "", 2, 0},
		{[]string{"dmtr-closed-europe-west1", "--yes"}, "", 1, 0},
		{[]string{"dmtr-can-europe-west1", "--yes"}, "failed", 1, 1},
		{[]string{"--project", "can", "--router-region", "europe-west1", "--name", "dmtr-*", "--yes"}, "", 0, 1},
		{[]string{}, "", 2, 0},
		{[]string{"--all", "dmtr-can-europe-west1"}, "", 2, 0},
		{[]string{"nope", "--yes"}, "", 2, 0},
		{[]string{"--all", "--concurrency", "0"}, "", 2, 0},
	} {
		awsAPI := &fakeAPI{routers: googleOnlyRouters, endWith: c.endWith}
		a := runFleet(t, awsAPI, "eu-west-3", append([]string{"routers", "upgrade"}, c.args...)...)
		gcpAPI := &fakeAPI{routers: verdictUpgradeRouters, endWith: c.endWith} // its AWS router is not seen
		g := gcpUpgradeRan(t, gcpAPI, nil, append([]string{"gcp", "routers", "upgrade"}, c.args...)...)
		if g.exit != c.exit || len(gcpAPI.posted) != c.posted {
			t.Errorf("%v: exit %d, posted %v, stderr %q", c.args, g.exit, gcpAPI.posted, g.stderr)
		}
		if g.exit != a.exit || g.stdout != a.stdout || g.stderr != a.stderr || !slices.Equal(gcpAPI.posted, awsAPI.posted) {
			t.Errorf("%v: gcp exit %d, posted %v\n%s%s\naws exit %d, posted %v\n%s%s", c.args, g.exit, gcpAPI.posted, g.stdout, g.stderr, a.exit, awsAPI.posted, a.stdout, a.stderr)
		}
	}
}

// The manager's region is --manager-region under dormeto gcp, in the messages too: gcp routers upgrade's, and gcp
// connect's and disconnect's, which find the manager with the same code.
func TestGcpCommandsNameManagerRegionWhenTheManagersRegionIsMissing(t *testing.T) {
	for _, args := range [][]string{{"gcp", "routers", "upgrade", "--all", "--yes"}, {"gcp", "connect", "--project", "p", "--yes"}, {"gcp", "disconnect", "--project", "p", "--yes"}} {
		out := fleetRan{api: &fakeAPI{routers: verdictUpgradeRouters}}
		deps := fakeFleetDeps(t, &out, "", nil) // the profile has no region
		root := &cobra.Command{Use: "dormeto", SilenceUsage: true}
		root.AddCommand(newGcp(gcpRuns{}, deps, "1.2.3"))
		var o, e bytes.Buffer
		root.SetOut(&o)
		root.SetErr(&e)
		root.SetIn(strings.NewReader(""))
		if exit := execute(root, args...); exit != 2 || e.String() != "--manager-region: the manager's region is needed (the profile has none)\n" {
			t.Errorf("%v: exit %d, stderr %q", args, exit, e.String())
		}
	}
	for _, args := range [][]string{{"gcp", "routers", "upgrade", "--all", "--yes"}, {"gcp", "connect", "--project", "p", "--yes"}} {
		r := gcpUpgradeRan(t, &fakeAPI{}, func(d *fleetDeps) {
			d.locator = func(awssdk.Config) fleet.Locator {
				return locatorFunc(func(context.Context, string, string) (string, error) { return "", fleet.ErrNoAPI })
			}
		}, args...)
		if r.exit != 1 || !strings.Contains(r.stderr, "(use --env, --manager-region or --api-url)") {
			t.Errorf("%v: exit %d, stderr %q", args, r.exit, r.stderr)
		}
	}
}

func TestGcpRoutersUpgradeAsksOnATerminal(t *testing.T) {
	var asked []string
	api := &fakeAPI{routers: verdictUpgradeRouters}
	r := gcpUpgradeRan(t, api, withTerminal(false, &asked), "gcp", "routers", "upgrade", "--all")
	if r.exit != 0 || len(api.posted) != 0 || len(asked) != 1 || asked[0] != "Upgrade 1 router to 0.45.0?" || !strings.Contains(r.stdout, "not confirmed: nothing started") {
		t.Errorf("exit %d, posted %v, asked %q, stdout %q, stderr %q", r.exit, api.posted, asked, r.stdout, r.stderr)
	}
}

// Its flags are `dormeto aws routers upgrade`'s, the manager's region as --manager-region (--region is a Google Cloud
// region in dormeto gcp): a --region, or any unknown flag, exits 2 before any call.
func TestGcpRoutersUpgradeTakesTheFlagsOfAwsRoutersUpgrade(t *testing.T) {
	root := newRoot(build{})
	want := flagNames(t, root, "aws", "routers", "upgrade")
	want[slices.Index(want, "region")] = "manager-region"
	want = slices.Delete(want, slices.Index(want, "account"), slices.Index(want, "account")+1) // --project alone: its routers are projects'
	slices.Sort(want)
	if got := flagNames(t, root, "gcp", "routers", "upgrade"); !slices.Equal(got, want) {
		t.Errorf("gcp routers upgrade takes %v, aws routers upgrade %v", got, want)
	}
	for _, args := range [][]string{{"--all", "--region", "eu-west-1"}, {"--account", "can", "--yes"}, {"--all", "--gcloud-configuration", "x"}, {"--all", "--env", "Bad"}, {"--all", "--timeout", "0s"}} {
		api := &fakeAPI{routers: verdictUpgradeRouters}
		r := gcpUpgradeRan(t, api, nil, append([]string{"gcp", "routers", "upgrade"}, args...)...)
		if r.exit != 2 || len(api.requests) != 0 || r.stderr == "" {
			t.Errorf("%v: exit %d, %d requests, stderr %q", args, r.exit, len(api.requests), r.stderr)
		}
	}
	out, _, _ := executed(t, build{}, "gcp", "routers", "upgrade", "--help")
	if !strings.Contains(out, "--manager-region is the manager's") || strings.Contains(out, "--region is the manager's") {
		t.Errorf("--router-region's help does not name --manager-region:\n%s", out)
	}
	if !strings.Contains(out, "only the routers of these Google Cloud projects (repeatable or comma-separated)") || strings.Contains(out, "AWS accounts") {
		t.Errorf("--project's help:\n%s", out)
	}
}

// The two ways to upgrade a Google Cloud router name each other, one line each, and both upgrade commands say what
// becomes of a Google Cloud router.
func TestHelpOfTheTwoWaysToUpgradeAGoogleCloudRouterNameEachOther(t *testing.T) {
	flat := func(args ...string) string {
		out, _, _ := executed(t, build{}, args...)
		return strings.Join(strings.Fields(out), " ")
	}
	upgrade, install, aws := flat("gcp", "routers", "upgrade", "--help"), flat("gcp", "routers", "install", "--help"), flat("aws", "routers", "upgrade", "--help")
	if !strings.Contains(upgrade, "`dormeto gcp routers install`") {
		t.Errorf("gcp routers upgrade's help does not name the install:\n%s", upgrade)
	}
	if !strings.Contains(install, "`dormeto gcp routers upgrade`") {
		t.Errorf("gcp routers install's help does not name the upgrade")
	}
	for name, help := range map[string]string{"gcp": upgrade, "aws": aws} {
		if !strings.Contains(help, "A Google Cloud router is upgraded when the manager says it can be") {
			t.Errorf("%s routers upgrade's help does not say what becomes of a Google Cloud router", name)
		}
	}
	// what each command reaches: every router of the manager under aws, the Google Cloud ones alone under gcp
	if !strings.Contains(aws, "--all takes neither: every router of the manager, AWS's and") || !strings.Contains(aws, "every router of the manager (takes no names nor filters)") {
		t.Errorf("aws routers upgrade's help does not say --all takes every router of the manager:\n%s", aws)
	}
	for _, want := range []string{"Upgrade the manager's Google Cloud routers",
		"every Google Cloud router of the manager (takes no names nor filters)", "An AWS router is never reached", "`dormeto aws routers upgrade`",
		"A router up to date, newer than the version available, of unknown version or busy with an operation is skipped"} {
		if !strings.Contains(upgrade, want) {
			t.Errorf("gcp routers upgrade's help lacks %q:\n%s", want, upgrade)
		}
	}
	if !strings.Contains(upgrade, "--all takes neither: every Google Cloud router of the manager)") || strings.Contains(upgrade, "Terraform") {
		t.Errorf("gcp routers upgrade's help names Terraform, which no Google Cloud router is written in:\n%s", upgrade)
	}
	group, _, _ := executed(t, build{}, "gcp", "routers", "--help")
	if !strings.Contains(group, "upgrade") {
		t.Errorf("gcp routers' help does not list upgrade:\n%s", group)
	}
}
