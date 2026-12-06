package main

// `dormeto gcp routers upgrade`: `dormeto aws routers upgrade`'s run, the manager found as gcp connect finds it.

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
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

// Both commands are one run: the same lines, the same routers and the same exit codes, for --all, a dry run, a named
// router the manager refuses, a failed operation and a bad command line.
func TestGcpRoutersUpgradeDoesWhatAwsRoutersUpgradeDoes(t *testing.T) {
	for _, c := range []struct {
		args    []string
		endWith string
		exit    int
		posted  int
	}{
		{[]string{"--all", "--yes", "--concurrency", "1"}, "", 0, 2},
		{[]string{"--all", "--dry-run"}, "", 0, 0},
		{[]string{"--all", "--yes", "--json", "--concurrency", "1"}, "", 0, 2},
		{[]string{"--all"}, "", 2, 0},
		{[]string{"dmtr-closed-europe-west1", "--yes"}, "", 1, 0},
		{[]string{"dmtr-can-europe-west1", "--yes"}, "failed", 1, 1},
		{[]string{"--account", "can", "--router-region", "europe-west1", "--name", "dmtr-*", "--yes"}, "", 0, 1},
		{[]string{"--project", "can", "--yes"}, "", 0, 1},
		{[]string{}, "", 2, 0},
		{[]string{"--all", "r1"}, "", 2, 0},
		{[]string{"nope", "--yes"}, "", 2, 0},
		{[]string{"--all", "--concurrency", "0"}, "", 2, 0},
	} {
		awsAPI := &fakeAPI{routers: verdictUpgradeRouters, endWith: c.endWith}
		a := runFleet(t, awsAPI, "eu-west-3", append([]string{"routers", "upgrade"}, c.args...)...)
		gcpAPI := &fakeAPI{routers: verdictUpgradeRouters, endWith: c.endWith}
		g := gcpUpgradeRan(t, gcpAPI, nil, append([]string{"gcp", "routers", "upgrade"}, c.args...)...)
		if g.exit != c.exit || len(gcpAPI.posted) != c.posted {
			t.Errorf("%v: exit %d, posted %v, stderr %q", c.args, g.exit, gcpAPI.posted, g.stderr)
		}
		if g.exit != a.exit || g.stdout != a.stdout || g.stderr != a.stderr || !slices.Equal(gcpAPI.posted, awsAPI.posted) {
			t.Errorf("%v: gcp exit %d, posted %v\n%s%s\naws exit %d, posted %v\n%s%s", c.args, g.exit, gcpAPI.posted, g.stdout, g.stderr, a.exit, awsAPI.posted, a.stdout, a.stderr)
		}
	}
}

func TestGcpRoutersUpgradeAsksOnATerminal(t *testing.T) {
	var asked []string
	api := &fakeAPI{routers: verdictUpgradeRouters}
	r := gcpUpgradeRan(t, api, withTerminal(false, &asked), "gcp", "routers", "upgrade", "--all")
	if r.exit != 0 || len(api.posted) != 0 || len(asked) != 1 || asked[0] != "Upgrade 2 routers to 0.45.0?" || !strings.Contains(r.stdout, "not confirmed: nothing started") {
		t.Errorf("exit %d, posted %v, asked %q, stdout %q, stderr %q", r.exit, api.posted, asked, r.stdout, r.stderr)
	}
}

// Its flags are `dormeto aws routers upgrade`'s, the manager's region as --manager-region (--region is a Google Cloud
// region in dormeto gcp): a --region, or any unknown flag, exits 2 before any call.
func TestGcpRoutersUpgradeTakesTheFlagsOfAwsRoutersUpgrade(t *testing.T) {
	root := newRoot(build{})
	want := flagNames(t, root, "aws", "routers", "upgrade")
	want[slices.Index(want, "region")] = "manager-region"
	slices.Sort(want)
	if got := flagNames(t, root, "gcp", "routers", "upgrade"); !slices.Equal(got, want) {
		t.Errorf("gcp routers upgrade takes %v, aws routers upgrade %v", got, want)
	}
	for _, args := range [][]string{{"--all", "--region", "eu-west-1"}, {"--all", "--gcloud-configuration", "x"}, {"--all", "--env", "Bad"}, {"--all", "--timeout", "0s"}} {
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
}

// The two ways to upgrade a Google Cloud router name each other, one line each, and both upgrade commands say what
// becomes of a Google Cloud router.
func TestHelpOfTheTwoWaysToUpgradeAGoogleCloudRouterNameEachOther(t *testing.T) {
	upgrade, _, _ := executed(t, build{}, "gcp", "routers", "upgrade", "--help")
	install, _, _ := executed(t, build{}, "gcp", "routers", "install", "--help")
	aws, _, _ := executed(t, build{}, "aws", "routers", "upgrade", "--help")
	if !strings.Contains(upgrade, "`dormeto gcp routers install`") {
		t.Errorf("gcp routers upgrade's help does not name the install:\n%s", upgrade)
	}
	if !strings.Contains(install, "`dormeto gcp routers upgrade`") {
		t.Errorf("gcp routers install's help does not name the upgrade")
	}
	for name, help := range map[string]string{"gcp": upgrade, "aws": aws} {
		for _, want := range []string{"A Google Cloud router is upgraded when the manager says it can be", "--all takes neither: every router of the manager"} {
			if !strings.Contains(help, want) {
				t.Errorf("%s routers upgrade's help lacks %q", name, want)
			}
		}
	}
	group, _, _ := executed(t, build{}, "gcp", "routers", "--help")
	if !strings.Contains(group, "upgrade") {
		t.Errorf("gcp routers' help does not list upgrade:\n%s", group)
	}
}
