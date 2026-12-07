package gcponboard

// A workload's fallback machine types after its onboarding: `dormeto gcp workloads settings --fallback-type`, the
// controller's PUT /v1/workloads/<id>/settings with `fallbackInstanceTypes` beside the released fields (router 0.46.0).

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Dormeto/cli/internal/install"
)

func TestWorkloadsSettingsSendTheFallbackTypesInOrderAndSayThem(t *testing.T) {
	g, r := settingsRig(t)
	r.IDs = []string{"shop"}
	r.Levels = map[string]any{"fallbackInstanceTypes": []string{"n2-standard-2", "e2-medium"}}
	mark := len(g.s.Calls())
	code, out := g.call(t, WorkloadsSettings, r)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	body := g.body(t, "PUT", controllerHost, "/v1/workloads/shop/settings")
	if !jsonEqual(body, map[string]any{"fallbackInstanceTypes": []string{"n2-standard-2", "e2-medium"}, "by": "me@example.com"}) {
		t.Fatalf("%v", body)
	}
	if got := g.controllerCalls(mark); !slices.Contains(got, "PUT /v1/workloads/shop/settings") {
		t.Fatalf("%v", got)
	}
	// The list turns the hibernation off unless the workload says true: the router's answer says so, and the line with it.
	if want := shopTarget + ": fallback types n2-standard-2, e2-medium (hibernate: off: the workload has fallback instance types)\n"; out != want {
		t.Fatalf("%q, want %q", out, want)
	}
	// workloads show says the list from then on.
	r.IDs, r.Levels, r.ID = nil, nil, "shop"
	if _, shown := g.call(t, WorkloadsShow, r); !hasRow(shown, "fallback machine types", "n2-standard-2, e2-medium") {
		t.Fatalf("%s", shown)
	}
}

func TestWorkloadsSettingsSendTheFallbackTypesBesideTheOtherSettings(t *testing.T) {
	g, r := settingsRig(t)
	r.IDs = []string{"shop"}
	r.Levels = map[string]any{"fallbackInstanceTypes": []string{"e2-medium"}, "idleMinutes": 30, "hibernate": ptr(true), "type": "batch"}
	code, out := g.call(t, WorkloadsSettings, r)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	body := g.body(t, "PUT", controllerHost, "/v1/workloads/shop/settings")
	if !jsonEqual(body, map[string]any{"fallbackInstanceTypes": []string{"e2-medium"}, "idleMinutes": 30, "hibernate": true, "type": "batch", "by": "me@example.com"}) {
		t.Fatalf("%v", body)
	}
	if want := shopTarget + ": hibernate to on, its settings, type batch, fallback types e2-medium (effective: on, set on this workload)\n"; out != want {
		t.Fatalf("%q, want %q", out, want)
	}
}

// An empty list removes them: sent as [], never null, and said none.
func TestWorkloadsSettingsRemoveTheFallbackTypesWithAnEmptyList(t *testing.T) {
	g, r := settingsRig(t)
	g.s.WorkloadDocs["shop"] = map[string]any{"fallbackInstanceTypes": []any{"e2-medium"}}
	r.IDs = []string{"shop"}
	r.Levels = map[string]any{"fallbackInstanceTypes": []string{}}
	mark := len(g.s.Calls())
	code, out := g.call(t, WorkloadsSettings, r)
	if code != 0 || out != shopTarget+": fallback types none\n" {
		t.Fatalf("exit %d: %q", code, out)
	}
	var sent string
	for _, c := range g.s.Calls()[mark:] {
		if c.Method == "PUT" && strings.HasSuffix(c.Path, "/v1/workloads/shop/settings") {
			sent = string(c.Body)
		}
	}
	if !strings.Contains(sent, `"fallbackInstanceTypes":[]`) {
		t.Fatalf("the body sent: %s", sent)
	}
	r.IDs, r.Levels, r.ID = nil, nil, "shop"
	if _, shown := g.call(t, WorkloadsShow, r); strings.Contains(shown, "fallback") {
		t.Fatalf("a list is still shown:\n%s", shown)
	}
}

// --json: the controller's answers by workload on stdout, which say the list back, the lines on stderr.
func TestWorkloadsSettingsJSONSaysTheFallbackTypesBack(t *testing.T) {
	g, r := settingsRig(t)
	r.IDs, r.JSON, r.Yes = []string{"shop", "web"}, true, true
	r.Levels = map[string]any{"fallbackInstanceTypes": []string{"e2-medium", "n2-standard-2"}}
	code, out, errs := g.split(t, WorkloadsSettings, r)
	if code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, out, errs)
	}
	for _, target := range []string{shopTarget, shopRouter + "/web"} {
		var answer struct {
			Level    string
			Settings struct {
				FallbackInstanceTypes []string
			}
			Hibernation struct{ From string }
		}
		if err := json.Unmarshal(byTarget(t, out, target), &answer); err != nil || answer.Level != "workload" ||
			!slices.Equal(answer.Settings.FallbackInstanceTypes, []string{"e2-medium", "n2-standard-2"}) || answer.Hibernation.From != "fallback-types" {
			t.Fatalf("%s: %v, %+v:\n%s", target, err, answer, out)
		}
	}
	contains(t, errs, shopTarget+": fallback types e2-medium, n2-standard-2", shopRouter+"/web: fallback types e2-medium, n2-standard-2")
}

func TestWorkloadsSettingsDryRunAndTheQuestionSayTheFallbackTypes(t *testing.T) {
	g, r := settingsRig(t)
	r.IDs, r.DryRun = []string{"shop", "web"}, true
	r.Levels = map[string]any{"fallbackInstanceTypes": []string{"e2-medium", "n2-standard-2"}}
	mark := len(g.s.Calls())
	code, out := g.call(t, WorkloadsSettings, r)
	if code != 0 || len(g.controllerCalls(mark)) != 0 {
		t.Fatalf("exit %d %v:\n%s", code, g.controllerCalls(mark), out)
	}
	contains(t, out, "dry run: "+shopTarget+": would PUT /v1/workloads/shop/settings, nothing sent\n  {\"fallbackInstanceTypes\":[\"e2-medium\",\"n2-standard-2\"]}\n",
		"dry run: "+shopRouter+"/web: would PUT /v1/workloads/web/settings, nothing sent\n")
	// Several workloads are asked what is set, as AWS's.
	var errs bytes.Buffer
	g.d.Err = &errs
	g.d.Terminal = true
	g.d.Prompter = install.NewPrompter(strings.NewReader("n\n"), &errs, true)
	r.DryRun = false
	code, out = g.call(t, WorkloadsSettings, r)
	if code != 0 || len(g.controllerCalls(mark)) != 0 || !strings.Contains(out, "not confirmed: nothing sent") {
		t.Fatalf("declined: exit %d %v:\n%s", code, g.controllerCalls(mark), out)
	}
	contains(t, errs.String(), "Set fallback types e2-medium, n2-standard-2 for "+shopTarget+", "+shopRouter+"/web? [y/N]: ")
	errs.Reset()
	g.d.Prompter = install.NewPrompter(strings.NewReader("n\n"), &errs, true)
	r.Levels = map[string]any{"fallbackInstanceTypes": []string{}}
	g.call(t, WorkloadsSettings, r)
	contains(t, errs.String(), "Set fallback types none for "+shopTarget+", "+shopRouter+"/web? [y/N]: ")
}

// The router checks each type against the workload's VMs: its problems are printed for that workload, the others go on.
func TestWorkloadsSettingsSayTheRoutersProblemsWithAFallbackType(t *testing.T) {
	const problems = "fallback machine type e2-medium does not exist in zone europe-west1-b, where VM vm-a is: name a type of that zone; " +
		"fallback machine types are for VMs of unmanaged instance groups: a managed group's machine type is its template's"
	g, r := settingsRig(t)
	g.s.SettingsProblem = problems
	r.IDs, r.Yes = []string{"shop", "web"}, true
	r.Levels = map[string]any{"fallbackInstanceTypes": []string{"e2-medium"}}
	code, out := g.call(t, WorkloadsSettings, r)
	if code != 1 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, shopTarget+": "+problems+"\n", shopRouter+"/web: "+problems+"\n")
	if strings.Contains(out, `{"error"`) || strings.Contains(out, "need a router") {
		t.Fatalf("%s", out)
	}
}

// A released router (older than 0.46.0) answers the list as an unknown setting: the refusal is printed for its workload,
// then, once, the version the setting needs and the install that brings it, as an older router's recurrences are said; the
// run ends there, the router being every workload's.
func TestWorkloadsSettingsSayARouterTooOldForTheFallbackTypes(t *testing.T) {
	const needs = "A workload's fallback types in its settings need a router of version 0.46.0 or later. Upgrade it with: dormeto gcp routers install --project dormeto-dev --region europe-west1 "
	for name, c := range map[string]struct {
		rig     func(*testing.T) *workloadsRig
		install string
	}{
		"a router of your own image":   {newWorkloadsRig, "--image <the router's image, 0.46.0 or later>"},
		"a router of the public image": {newPublicWorkloadsRig, "--version " + embeddedRouterVersion()},
	} {
		g := c.rig(t)
		g.s.Workloads["shop"], g.s.Workloads["web"] = "AWAKE", "AWAKE"
		g.s.ControllerBeforeFallbackSetting = true
		r := workloadsEurope
		r.IDs, r.Yes = []string{"shop", "web"}, true
		r.Levels = map[string]any{"fallbackInstanceTypes": []string{"e2-medium"}, "idleMinutes": 30}
		mark := len(g.s.Calls())
		code, out := g.call(t, WorkloadsSettings, r)
		if want := shopTarget + ": settings: unknown setting fallbackInstanceTypes\n" + needs + c.install + "\n"; code != 1 || out != want {
			t.Fatalf("%s: exit %d: %q, want %q", name, code, out, want)
		}
		if puts := slices.DeleteFunc(g.controllerCalls(mark), func(c string) bool { return !strings.HasPrefix(c, "PUT ") }); !slices.Equal(puts, []string{"PUT /v1/workloads/shop/settings"}) {
			t.Fatalf("%s: %v", name, puts)
		}
		// --json: AWS's map of no answer on stdout, the words on stderr.
		r.JSON = true
		code, stdout, stderr := g.split(t, WorkloadsSettings, r)
		if code != 1 || compacted(stdout) != "{}" || !strings.Contains(stderr, needs) {
			t.Fatalf("%s --json: exit %d, stdout %q, stderr %q", name, code, stdout, stderr)
		}
		// Its other settings go on as before.
		r.JSON, r.Levels = false, map[string]any{"idleMinutes": 30}
		if code, out := g.call(t, WorkloadsSettings, r); code != 0 || strings.Contains(out, "0.46.0") {
			t.Fatalf("%s, without the list: exit %d:\n%s", name, code, out)
		}
	}
}

// A standalone workload's list is in its router's status: workloads show says it as an HTTP workload's, absent when none.
func TestWorkloadsShowOfAStandaloneWorkloadSaysItsFallbackTypes(t *testing.T) {
	g := newWorkloadsRig(t)
	g.standaloneAgent()
	r := workloadsEurope
	r.ID = "build-agent"
	if _, out := g.call(t, WorkloadsShow, r); strings.Contains(out, "fallback") {
		t.Fatalf("a row without a list:\n%s", out)
	}
	g.s.Lock()
	g.s.Statuses["build-agent"]["fallbackInstanceTypes"] = []any{"e2-medium", "n2-standard-2"}
	g.s.Unlock()
	code, out := g.call(t, WorkloadsShow, r)
	if code != 0 || !hasRow(out, "fallback machine types", "e2-medium, n2-standard-2") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

// The README and the CHANGELOG say an older router's answer and what the command adds, with the code's version.
func TestTheDocsSayARouterTooOldForTheFallbackTypes(t *testing.T) {
	for _, file := range []string{"README.md", "CHANGELOG.md"} {
		b, err := os.ReadFile("../../" + file)
		if err != nil {
			t.Fatal(err)
		}
		flat := strings.Join(strings.Fields(string(b)), " ")
		for _, w := range []string{
			"`settings: unknown setting " + fallbackTypesKey + "`",
			"`A workload's fallback types in its settings need a router of version " + fallbackSettingRouter + " or later. Upgrade it with: dormeto gcp routers install --project <project> --region <region> --version <this CLI's>`",
			"`--image <the router's image, " + fallbackSettingRouter + " or later>`",
		} {
			if !strings.Contains(flat, w) {
				t.Errorf("%s lacks %q", file, w)
			}
		}
	}
}
