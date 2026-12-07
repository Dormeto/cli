package main

// A workload's fallback types after its onboarding: `--fallback-type` on `dormeto aws workloads settings` (the manager's
// PUT …/settings, `fallbackInstanceTypes` beside the other settings) and on `dormeto gcp workloads settings` (the router's),
// with the onboarding's flag, checks and words; `none`, alone, removes the list.

import (
	"io"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Dormeto/cli/internal/fleet"
	"github.com/Dormeto/cli/internal/gcponboard"
)

// fbAPI is a fake manager for a workload's fallback types: it records the writes and the reads of the routers, lists the
// routers with their clouds, and answers a settings write with answer, or refuses it with status and refusal.
type fbAPI struct {
	mu          sync.Mutex
	writes      []string
	routerReads int
	routers     string // the rows of GET /routers ("" for a manager that lists none)
	answer      string // the answer of a settings write ("" for {})
	status      int    // the status of a refused settings write
	refusal     string // its body
}

func (a *fbAPI) handler(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/iam/routers":
		a.routerReads++
		io.WriteString(w, `{"routers":[`+a.routers+`]}`)
	case r.Method == http.MethodGet && r.URL.Path == "/iam/workloads":
		io.WriteString(w, `{"workloads":[{"workloadId":"w-1","router":"prod-eu","state":"ASLEEP","tags":{"team":"a"}},{"workloadId":"w-2","router":"prod-eu","state":"ASLEEP","tags":{"team":"a"}}],"total":2,"cursor":null}`)
	case r.Method == http.MethodGet:
		io.WriteString(w, `{"state":"AWAKE","tags":{"team":"a"}}`)
	default:
		a.writes = append(a.writes, r.Method+" "+r.URL.Path+" "+string(body))
		if a.status != 0 {
			w.WriteHeader(a.status)
			io.WriteString(w, a.refusal)
			return
		}
		io.WriteString(w, orString(a.answer, `{}`))
	}
}

const (
	bothClouds  = `{"name":"prod-eu","cloud":"aws","region":"eu-west-1"},{"name":"gcp-dev","cloud":"gcp","region":"europe-west1"}`
	sixEC2Types = "--fallback-type t3a.medium --fallback-type t3a.large --fallback-type m6i.large --fallback-type m6i.xlarge --fallback-type c6i.large --fallback-type c6i.xlarge"
)

func runFB(t *testing.T, a *fbAPI, tune func(*fleetDeps), args ...string) fleetRan {
	t.Helper()
	return runFleetWith(t, &fakeAPI{custom: a.handler}, "eu-west-1", tune, append([]string{"workloads", "settings"}, args...)...)
}

func TestWorkloadsSettingsSendsTheFallbackTypesInOrderAloneOrBesideTheOtherSettings(t *testing.T) {
	for _, c := range []struct {
		args       []string
		sent, said string
	}{
		{[]string{"--fallback-type", "t3a.medium", "--fallback-type", "m5.large"}, `{"fallbackInstanceTypes":["t3a.medium","m5.large"]}`, "prod-eu/w-1: fallback types t3a.medium, m5.large\n"},
		{[]string{"--fallback-type", "m5.large", "--fallback-type", "t3a.medium"}, `{"fallbackInstanceTypes":["m5.large","t3a.medium"]}`, "prod-eu/w-1: fallback types m5.large, t3a.medium\n"},
		{[]string{"--hibernate", "true", "--idle-minutes", "45", "--type", "api", "--fallback-type", "t3a.medium"},
			`{"fallbackInstanceTypes":["t3a.medium"],"hibernate":true,"idleMinutes":45,"type":"api"}`, "prod-eu/w-1: hibernate to on, its settings, type api, fallback types t3a.medium\n"},
		// none, alone, removes the list: the manager's empty list.
		{[]string{"--fallback-type", "none"}, `{"fallbackInstanceTypes":[]}`, "prod-eu/w-1: fallback types none\n"},
		{[]string{"--fallback-type", "none", "--hibernate", "inherit"}, `{"fallbackInstanceTypes":[],"hibernate":null}`, "prod-eu/w-1: hibernate to inherit, fallback types none\n"},
		// A machine type for a workload whose router's cloud the manager does not say: the manager checks it.
		{[]string{"--fallback-type", "e2-medium"}, `{"fallbackInstanceTypes":["e2-medium"]}`, "prod-eu/w-1: fallback types e2-medium\n"},
	} {
		a := &fbAPI{}
		r := runFB(t, a, nil, append([]string{"prod-eu/w-1"}, c.args...)...)
		if want := []string{`PUT /iam/workloads/prod-eu/w-1/settings ` + c.sent}; r.exit != 0 || !reflect.DeepEqual(a.writes, want) || r.stdout != c.said {
			t.Errorf("%q: exit %d, writes %q, stdout %q, stderr %q", c.args, r.exit, a.writes, r.stdout, r.stderr)
		}
	}
}

// The checks before any call are the onboarding's, in its words: one function for both commands.
func TestWorkloadsSettingsRefusesAFallbackListAsTheOnboardingDoesBeforeAnyCall(t *testing.T) {
	for _, c := range []struct{ args, want string }{
		{sixEC2Types, "--fallback-type: at most 5 (6 given)\n"},
		{"--fallback-type medium", "--fallback-type: \"medium\" is neither an EC2 instance type such as t3a.medium nor a Compute Engine machine type such as e2-medium\n"},
		{"--fallback-type t3a.medium --fallback-type e2", "--fallback-type: \"e2\" is neither an EC2 instance type such as t3a.medium nor a Compute Engine machine type such as e2-medium\n"},
	} {
		a := &fbAPI{routers: bothClouds}
		r := runFB(t, a, nil, append([]string{"prod-eu/w-1"}, strings.Fields(c.args)...)...)
		if r.exit != 2 || len(a.writes) != 0 || a.routerReads != 0 || r.stderr != c.want {
			t.Errorf("settings %q: exit %d, writes %q, %d reads of the routers, stderr %q", c.args, r.exit, a.writes, a.routerReads, r.stderr)
		}
		ob := pendingAPI()
		o := runOB(t, ob, nil, append([]string{"workloads", "onboard", tgAPI}, strings.Fields(c.args)...)...)
		if o.exit != 2 || len(ob.writes) != 0 || o.stderr != r.stderr {
			t.Errorf("onboard %q: exit %d, writes %q, stderr %q, the settings' %q", c.args, o.exit, ob.writes, o.stderr, r.stderr)
		}
	}
	// What only the settings take: none, alone; an empty value is no type.
	for args, want := range map[string]string{
		"--fallback-type none --fallback-type t3a.medium": "--fallback-type: none removes the list: give it alone\n",
		"--fallback-type none --fallback-type none":       "--fallback-type: none removes the list: give it alone\n",
		"--fallback-type=": "--fallback-type: \"\" is neither an EC2 instance type such as t3a.medium nor a Compute Engine machine type such as e2-medium\n",
	} {
		a := &fbAPI{}
		if r := runFB(t, a, nil, append([]string{"prod-eu/w-1"}, strings.Fields(args)...)...); r.exit != 2 || len(a.writes) != 0 || r.stderr != want {
			t.Errorf("%q: exit %d, writes %q, stderr %q", args, r.exit, a.writes, r.stderr)
		}
	}
}

// The type's form is its workload's cloud's, read from the manager's routers as the onboarding reads its candidate's:
// refused for the whole run before anything is sent, with the onboarding's words after the workload.
func TestWorkloadsSettingsRefusesAFallbackTypeOfTheOtherCloudBeforeAnyWrite(t *testing.T) {
	for _, c := range []struct {
		targets []string
		args    string
		want    string
	}{
		{[]string{"prod-eu/w-1"}, "--fallback-type e2-medium", "prod-eu/w-1: --fallback-type: \"e2-medium\" is not an EC2 instance type such as t3a.medium\n"},
		{[]string{"gcp-dev/web"}, "--fallback-type t3a.medium", "gcp-dev/web: --fallback-type: \"t3a.medium\" is not a Compute Engine machine type such as e2-medium\n"},
		{[]string{"gcp-dev/web"}, "--fallback-type e2-medium --fallback-type e2-medium", "gcp-dev/web: --fallback-type: e2-medium is named twice\n"},
		// A selection of both clouds takes no list: the first workload it does not fit is named.
		{[]string{"prod-eu/w-1", "gcp-dev/web"}, "--fallback-type t3a.medium --yes", "gcp-dev/web: --fallback-type: \"t3a.medium\" is not a Compute Engine machine type such as e2-medium\n"},
	} {
		a := &fbAPI{routers: bothClouds}
		r := runFB(t, a, nil, append(slices.Clone(c.targets), strings.Fields(c.args)...)...)
		if r.exit != 2 || len(a.writes) != 0 || r.stderr != c.want || r.stdout != "" {
			t.Errorf("%v %q: exit %d, writes %q, stdout %q, stderr %q", c.targets, c.args, r.exit, a.writes, r.stdout, r.stderr)
		}
	}
	// The words are the onboarding's of a candidate of that cloud.
	ob := &obAPI{pending: []string{gcpCandidate()}}
	if o := runOB(t, ob, nil, "workloads", "onboard", "web", "--fallback-type", "t3a.medium"); o.exit != 2 || o.stderr != "--fallback-type: \"t3a.medium\" is not a Compute Engine machine type such as e2-medium\n" {
		t.Errorf("onboard: exit %d, stderr %q", o.exit, o.stderr)
	}
	// Each cloud's own types are sent, a Google Cloud workload's through the manager as an AWS one's; an AWS list may name a
	// type twice, as at its onboarding.
	for target, args := range map[string]string{"gcp-dev/web": "--fallback-type e2-medium --fallback-type n2-standard-2", "prod-eu/w-1": "--fallback-type t3a.medium --fallback-type t3a.medium"} {
		a := &fbAPI{routers: bothClouds}
		if r := runFB(t, a, nil, append([]string{target}, strings.Fields(args)...)...); r.exit != 0 || len(a.writes) != 1 || a.routerReads != 1 {
			t.Errorf("%s %q: exit %d, writes %q, %d reads of the routers, stderr %q", target, args, r.exit, a.writes, a.routerReads, r.stderr)
		}
	}
	// Removing the list reads no router: an empty list is every cloud's.
	a := &fbAPI{routers: bothClouds}
	if r := runFB(t, a, nil, "gcp-dev/web", "--fallback-type", "none"); r.exit != 0 || a.routerReads != 0 || !reflect.DeepEqual(a.writes, []string{`PUT /iam/workloads/gcp-dev/web/settings {"fallbackInstanceTypes":[]}`}) {
		t.Errorf("none: exit %d, %d reads of the routers, writes %q, stderr %q", r.exit, a.routerReads, a.writes, r.stderr)
	}
}

func TestWorkloadsSettingsFallbackTypesDryRunJSONAndTheQuestion(t *testing.T) {
	const said = "dry run: prod-eu/w-1: would PUT /iam/workloads/prod-eu/w-1/settings, nothing sent\n  {\"fallbackInstanceTypes\":[\"t3a.medium\",\"m5.large\"]}\n"
	a := &fbAPI{routers: bothClouds}
	r := runFB(t, a, nil, "prod-eu/w-1", "--fallback-type", "t3a.medium", "--fallback-type", "m5.large", "--dry-run")
	if r.exit != 0 || len(a.writes) != 0 || r.stdout != said {
		t.Errorf("--dry-run: exit %d, writes %q, stdout %q, stderr %q", r.exit, a.writes, r.stdout, r.stderr)
	}
	r = runFB(t, a, nil, "prod-eu/w-1", "--fallback-type", "t3a.medium", "--fallback-type", "m5.large", "--dry-run", "--json")
	if want := `{"dryRun":true,"targets":["prod-eu/w-1"]}`; r.exit != 0 || len(a.writes) != 0 || compactJSON(t, r.stdout) != want || r.stderr != said {
		t.Errorf("--dry-run --json: exit %d, writes %q, stdout %q, stderr %q", r.exit, a.writes, r.stdout, r.stderr)
	}
	// A dry run refuses the other cloud's type as the run does.
	if r := runFB(t, a, nil, "prod-eu/w-1", "--fallback-type", "e2-medium", "--dry-run"); r.exit != 2 || !strings.Contains(r.stderr, "is not an EC2 instance type such as t3a.medium") {
		t.Errorf("--dry-run of the other cloud's type: exit %d, stderr %q", r.exit, r.stderr)
	}
	// Several targets are asked what is set, the list in its order; by tag as by name.
	var asked []string
	b := &fbAPI{}
	r = runFB(t, b, withTerminal(true, &asked), "--tag", "team=a", "--fallback-type", "t3a.medium", "--fallback-type", "m5.large")
	if want := []string{"Set fallback types t3a.medium, m5.large for 2 workloads?"}; r.exit != 0 || !reflect.DeepEqual(asked, want) || len(b.writes) != 2 {
		t.Errorf("asked %q, exit %d, writes %q, stderr %q", asked, r.exit, b.writes, r.stderr)
	}
	asked = nil
	c := &fbAPI{}
	runFB(t, c, withTerminal(false, &asked), "prod-eu/w-1", "prod-eu/w-2", "--fallback-type", "none")
	if want := []string{"Set fallback types none for 2 workloads?"}; !reflect.DeepEqual(asked, want) || len(c.writes) != 0 {
		t.Errorf("asked %q, writes %q", asked, c.writes)
	}
}

// The manager's answer says the list back and the hibernation it resolves: a list turns it off unless the workload says true.
func TestWorkloadsSettingsSaysWhatAFallbackListDoesToTheHibernation(t *testing.T) {
	const answer = `{"level":"workload","settings":{"fallbackInstanceTypes":["t3a.medium","m5.large"]},"hibernation":{"hibernate":false,"from":"fallback-types","workload":null,"router":null,"manager":true},"resolved":{"idleMinutes":15}}`
	a := &fbAPI{answer: answer}
	r := runFB(t, a, nil, "prod-eu/w-1", "--fallback-type", "t3a.medium", "--fallback-type", "m5.large")
	if want := "prod-eu/w-1: fallback types t3a.medium, m5.large (hibernate: off: the workload has fallback instance types)\n"; r.exit != 0 || r.stdout != want {
		t.Errorf("exit %d, stdout %q, stderr %q", r.exit, r.stdout, r.stderr)
	}
	// --json: the manager's answer by workload on stdout, the line on stderr.
	r = runFB(t, a, nil, "prod-eu/w-1", "--fallback-type", "t3a.medium", "--fallback-type", "m5.large", "--json")
	if want := `{"prod-eu/w-1":` + answer + `}`; r.exit != 0 || compactJSON(t, r.stdout) != want || !strings.HasPrefix(r.stderr, "prod-eu/w-1: fallback types t3a.medium, m5.large (hibernate: off") {
		t.Errorf("--json: exit %d, stdout %q, stderr %q", r.exit, r.stdout, r.stderr)
	}
	// With --hibernate, the line is its own: the effective value, once.
	b := &fbAPI{answer: `{"level":"workload","settings":{"hibernate":true,"fallbackInstanceTypes":["t3a.medium"]},"hibernation":{"hibernate":true,"from":"workload"}}`}
	r = runFB(t, b, nil, "prod-eu/w-1", "--hibernate", "true", "--fallback-type", "t3a.medium")
	if want := "prod-eu/w-1: hibernate to on, fallback types t3a.medium (effective: on, set on this workload)\n"; r.exit != 0 || r.stdout != want {
		t.Errorf("with --hibernate: exit %d, stdout %q, stderr %q", r.exit, r.stdout, r.stderr)
	}
	// A list removed, or one that leaves the hibernation to another level, adds nothing.
	c := &fbAPI{answer: `{"level":"workload","settings":{"fallbackInstanceTypes":[]},"hibernation":{"hibernate":true,"from":"router"}}`}
	if r := runFB(t, c, nil, "prod-eu/w-1", "--fallback-type", "none"); r.exit != 0 || r.stdout != "prod-eu/w-1: fallback types none\n" {
		t.Errorf("none: exit %d, stdout %q, stderr %q", r.exit, r.stdout, r.stderr)
	}
}

// The manager's refusals are printed for their workload as its other settings' are (exit 1): its and the router's problems,
// a workload Terraform wrote, a router before the setting; a manager before it is said with what it answers.
func TestWorkloadsSettingsPrintsTheManagersRefusalsOfAFallbackList(t *testing.T) {
	for name, c := range map[string]struct {
		status        int
		refusal, want string
	}{
		"the router's problems": {400, `{"error":"bad_request","message":"fallback machine type e2-medium does not exist in zone europe-west1-b, where VM vm-a is: name a type of that zone; fallback machine types are for VMs of unmanaged instance groups: a managed group's machine type is its template's"}`,
			"prod-eu/w-1: fallback machine type e2-medium does not exist in zone europe-west1-b, where VM vm-a is: name a type of that zone; fallback machine types are for VMs of unmanaged instance groups: a managed group's machine type is its template's\n"},
		"a Terraform workload": {409, `{"error":"conflict","message":"workload w-1 was written by Terraform: set fallback_instance_types in its workload module"}`,
			"prod-eu/w-1: workload w-1 was written by Terraform: set fallback_instance_types in its workload module\n"},
		"an older router": {409, `{"error":"conflict","message":"router prod-eu is older than 0.46.0: upgrade it to change a workload's fallback types"}`,
			"prod-eu/w-1: router prod-eu is older than 0.46.0: upgrade it to change a workload's fallback types\n"},
		"an older manager": {400, `{"error":"bad_request","message":"unknown setting fallbackInstanceTypes"}`,
			"prod-eu/w-1: --fallback-type needs a manager later than 0.28.0 (unknown setting fallbackInstanceTypes)\n"},
	} {
		a := &fbAPI{status: c.status, refusal: c.refusal}
		r := runFB(t, a, nil, "prod-eu/w-1", "--fallback-type", "t3a.medium")
		if r.exit != 1 || len(a.writes) != 1 || r.stderr != c.want || r.stdout != "" {
			t.Errorf("%s: exit %d, writes %q, stdout %q, stderr %q", name, r.exit, a.writes, r.stdout, r.stderr)
		}
	}
	// Another setting's refusal by an older manager is not the list's.
	a := &fbAPI{status: 400, refusal: `{"error":"bad_request","message":"unknown setting fallbackInstanceTypes"}`}
	if r := runFB(t, a, nil, "prod-eu/w-1", "--idle-minutes", "30"); r.exit != 1 || r.stderr != "prod-eu/w-1: unknown setting fallbackInstanceTypes\n" {
		t.Errorf("without the flag: exit %d, stderr %q", r.exit, r.stderr)
	}
}

// The list is a workload's: the commands of the other levels (the organization, a router, a type) have no such flag.
func TestTheFallbackTypesAreAWorkloadsSettingOnBothSubtrees(t *testing.T) {
	root := newRoot(build{})
	for path, want := range map[string]bool{
		"aws workloads settings": true, "gcp workloads settings": true, "aws workloads onboard": true, "gcp workloads onboard": true,
		"aws settings set": false, "aws routers settings": false, "aws types set": false, "gcp routers settings": false,
	} {
		c, _, err := root.Find(strings.Fields(path))
		if err != nil || c.CommandPath() != "dormeto "+path {
			t.Fatalf("%s: %v", path, err)
		}
		if got := c.Flags().Lookup("fallback-type") != nil; got != want {
			t.Errorf("%s has --fallback-type: %v, want %v", path, got, want)
		}
	}
	for _, args := range [][]string{
		{"aws", "settings", "set", "--fallback-type", "t3a.medium"}, {"aws", "routers", "settings", "prod-eu", "--fallback-type", "t3a.medium"},
		{"aws", "types", "set", "api", "--fallback-type", "t3a.medium"}, {"gcp", "routers", "settings", "--project", "p", "--region", "europe-west1", "--fallback-type", "e2-medium"},
	} {
		if _, errs, code := executed(t, build{}, args...); code != 2 || !strings.Contains(errs, "unknown flag: --fallback-type") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errs)
		}
	}
}

// One flag, one sentence: both settings commands say the onboarding's and how the list is replaced and removed; each
// command's help names the flag.
func TestBothWorkloadsSettingsSayTheFallbackTypeFlagAlike(t *testing.T) {
	var lines []string
	for _, command := range [][]string{{"aws", "workloads", "settings"}, {"gcp", "workloads", "settings"}} {
		out, _, code := executed(t, build{}, append(slices.Clone(command), "--help")...)
		if code != 0 {
			t.Fatalf("%v: %d", command, code)
		}
		line := strings.Join(strings.Fields(helpLine(out, "--fallback-type")), " ")
		if want := "--fallback-type stringArray " + sharedOnboardHelp["fallback-type"] + "; the list given replaces the workload's, in its order; none, alone, removes it"; line != want {
			t.Errorf("%v: %q, want %q", command, line, want)
		}
		lines = append(lines, line)
		long, _, _ := strings.Cut(strings.Join(strings.Fields(out), " "), " Usage: ")
		if !strings.Contains(long, "--fallback-type") || !strings.Contains(long, "none, alone, removes") {
			t.Errorf("%v: the help's text does not say --fallback-type and none:\n%s", command, long)
		}
	}
	if lines[0] != lines[1] {
		t.Errorf("aws says %q, gcp says %q", lines[0], lines[1])
	}
	// What the hibernation's sentence says of a list stays, now that the list changes after the onboarding.
	out, _, _ := executed(t, build{}, "aws", "workloads", "settings", "--help")
	if flat := strings.Join(strings.Fields(out), " "); !strings.Contains(flat, "A workload with fallback types (--fallback-type) does not hibernate unless it is set true on the workload itself") {
		t.Errorf("the help no longer says what a list does to the hibernation:\n%s", flat)
	}
}

// `workloads show` says the list the manager's view carries, absent when the workload has none: instance types on AWS,
// machine types for a Google Cloud workload, an HTTP workload's as a standalone one's.
func TestWorkloadsShowPrintsTheFallbackTypes(t *testing.T) {
	row := func(label, value string) *regexp.Regexp {
		return regexp.MustCompile(`(?m)^ +` + label + ` +` + regexp.QuoteMeta(value) + `$`)
	}
	out := showWorkloadWith(t, `,"fallbackInstanceTypes":["t3a.medium","m5.large"]`)
	if !row("fallback instance types", "t3a.medium, m5.large").MatchString(out) {
		t.Errorf("no row of the list:\n%s", out)
	}
	out = showWorkloadWith(t, `,"cloud":"gcp","fallbackInstanceTypes":["e2-medium"]`)
	if !row("fallback machine types", "e2-medium").MatchString(out) || strings.Contains(out, "fallback instance types") {
		t.Errorf("a Google Cloud workload's list:\n%s", out)
	}
	out = showWorkloadWith(t, `,"kind":"standalone","resourceArn":"arn:aws:ec2:eu-west-1:111111111111:instance/i-0abc","fallbackInstanceTypes":["t3a.medium"]`)
	if !row("fallback instance types", "t3a.medium").MatchString(out) {
		t.Errorf("a standalone workload's list:\n%s", out)
	}
	for _, none := range []string{"", `,"fallbackInstanceTypes":[]`, `,"kind":"standalone"`} {
		if out := showWorkloadWith(t, none); strings.Contains(out, "fallback") {
			t.Errorf("%q: a row without a list:\n%s", none, out)
		}
	}
}

func TestGcpWorkloadsSettingsReadTheFallbackTypesIntoTheBody(t *testing.T) {
	for _, c := range []struct {
		args []string
		want map[string]any
	}{
		{[]string{"--fallback-type", "e2-medium", "--fallback-type", "n2-standard-2"}, map[string]any{"fallbackInstanceTypes": []string{"e2-medium", "n2-standard-2"}}},
		{[]string{"--fallback-type", "n2-standard-2", "--idle-minutes", "30", "--hibernate", "true", "--type", "batch"},
			map[string]any{"fallbackInstanceTypes": []string{"n2-standard-2"}, "idleMinutes": 30, "hibernate": true, "type": "batch"}},
		// none, alone, removes the list: the router's empty list, never null.
		{[]string{"--fallback-type", "none"}, map[string]any{"fallbackInstanceTypes": []string{}}},
	} {
		calls, errs, exit := gcpRan(t, 0, append([]string{"gcp", "workloads", "settings", "shop", "web"}, settingsArgs(c.args...)...)...)
		if exit != 0 || errs != "" || len(calls) != 1 || calls[0].run != "workloads settings" || !sameJSON(calls[0].r.Levels, c.want) {
			t.Errorf("%v: exit %d, stderr %q, calls %v", c.args, exit, errs, calls)
		}
	}
}

// The checks before any call are gcp workloads onboard's, in its words: one function for both commands.
func TestGcpWorkloadsSettingsRefuseAFallbackListAsItsOnboardingDoes(t *testing.T) {
	for _, c := range []struct{ args, want string }{
		{"--fallback-type e2-medium --fallback-type e2-small --fallback-type n1-standard-1 --fallback-type n2-standard-2 --fallback-type n2-standard-4 --fallback-type c2-standard-4", "--fallback-type: at most 5 (6 given)\n"},
		{"--fallback-type t3a.medium", "--fallback-type: \"t3a.medium\" is not a machine type such as e2-medium\n"},
		{"--fallback-type e2-small --fallback-type e2-small", "--fallback-type: e2-small is named twice\n"},
		{"--fallback-type=", "--fallback-type: \"\" is not a machine type such as e2-medium\n"},
	} {
		calls, errs, exit := gcpRan(t, 0, append([]string{"gcp", "workloads", "settings", "shop"}, settingsArgs(strings.Fields(c.args)...)...)...)
		if exit != 2 || len(calls) != 0 || errs != c.want {
			t.Errorf("settings %q: exit %d, calls %v, stderr %q", c.args, exit, calls, errs)
		}
		calls, onboard, exit := gcpRan(t, 0, append(strings.Fields(onboardArgs), strings.Fields(c.args)...)...)
		if exit != 2 || len(calls) != 0 || onboard != errs {
			t.Errorf("onboard %q: exit %d, calls %v, stderr %q, the settings' %q", c.args, exit, calls, onboard, errs)
		}
	}
	for _, args := range []string{"--fallback-type none --fallback-type e2-medium", "--fallback-type none --fallback-type none"} {
		calls, errs, exit := gcpRan(t, 0, append([]string{"gcp", "workloads", "settings", "shop"}, settingsArgs(strings.Fields(args)...)...)...)
		if exit != 2 || len(calls) != 0 || errs != "--fallback-type: none removes the list: give it alone\n" {
			t.Errorf("%q: exit %d, calls %v, stderr %q", args, exit, calls, errs)
		}
	}
}

// One dry-run text on both subtrees, as their other settings': the request and its body, the list in its order.
func TestTheTwinsDryRunsSayAFallbackListAlike(t *testing.T) {
	runs := gcpTwinRig(t)
	const router = "dmtr-dormeto-dev-europe-west1"
	a := &fbAPI{}
	r := runFB(t, a, nil, "r1/w-1", "--fallback-type", "e2-medium", "--fallback-type", "n2-standard-2", "--dry-run")
	if want := "dry run: r1/w-1: would PUT /iam/workloads/r1/w-1/settings, nothing sent\n  {\"fallbackInstanceTypes\":[\"e2-medium\",\"n2-standard-2\"]}\n"; r.exit != 0 || len(a.writes) != 0 || r.stdout != want {
		t.Errorf("aws: exit %d, writes %q, stdout %q, stderr %q", r.exit, a.writes, r.stdout, r.stderr)
	}
	for args, body := range map[string]string{"--fallback-type e2-medium --fallback-type n2-standard-2": `["e2-medium","n2-standard-2"]`, "--fallback-type none": `[]`} {
		says := "dry run: " + router + "/shop: would PUT /v1/workloads/shop/settings, nothing sent\n  {\"fallbackInstanceTypes\":" + body + "}\n"
		line := slices.Concat([]string{"gcp", "workloads", "settings", "shop", "--project", "dormeto-dev", "--region", "europe-west1", "--dry-run"}, strings.Fields(args))
		if stdout, stderr, exit := gcpRanOn(runs, line...); exit != 0 || stdout != says {
			t.Errorf("gcp %q: exit %d, stdout %q, want %q, stderr %q", args, exit, stdout, says, stderr)
		}
		stdout, stderr, exit := gcpRanOn(runs, append(line, "--json")...)
		if want := `{"dryRun":true,"targets":["` + router + `/shop"]}`; exit != 0 || compactJSON(t, stdout) != want || stderr != says {
			t.Errorf("gcp %q --json: exit %d, stdout %q, stderr %q", args, exit, stdout, stderr)
		}
	}
}

// The README and the CHANGELOG say the flag in the words the commands print: each sentence is taken from the code.
func TestTheDocsSayTheFallbackTypesOfWorkloadsSettingsInTheCodesWords(t *testing.T) {
	six := strings.Fields(strings.ReplaceAll(sixEC2Types, "--fallback-type ", ""))
	_, alone := settingsFallbackTypes([]string{fallbackNone, "t3a.medium"})
	words := []string{
		checkFallbackTypes(six).Error(), alone.Error(),
		"prod-eu/w-1: " + checkFallbackTypesOf(false, []string{"e2-medium"}).Error(),
		needsFallbackManager(&fleet.APIError{Status: http.StatusBadRequest, Message: "unknown setting fallbackInstanceTypes"}).Error(),
		fleet.FallbackTypesWords([]string{"t3a.medium", "m5.large"}), fleet.FallbackTypesWords(nil),
		strings.TrimSpace(fleet.FallbackTypesEffect(&fleet.Hibernation{From: "fallback-types"})),
		gcponboard.CheckFallbackTypes([]string{"t3a.medium"}).Error(), gcponboard.CheckFallbackTypes([]string{"e2-small", "e2-small"}).Error(),
		"`--fallback-type " + fallbackNone + "`, alone, removes",
	}
	docs := map[string]string{}
	for _, file := range []string{"README.md", "CHANGELOG.md"} {
		b, err := os.ReadFile("../../" + file)
		if err != nil {
			t.Fatal(err)
		}
		docs[file] = strings.Join(strings.Fields(string(b)), " ")
		for _, w := range words {
			if !strings.Contains(docs[file], w) {
				t.Errorf("%s lacks %q", file, w)
			}
		}
	}
	for _, w := range []string{
		"dormeto aws workloads settings prod-eu/w-1 --fallback-type t3a.medium --fallback-type m5.large", "dormeto aws workloads settings prod-eu/w-1 --fallback-type none",
		"dormeto gcp workloads settings shop --project my-project --region europe-west1 --fallback-type e2-medium --fallback-type n2-standard-2",
		"dormeto gcp workloads settings shop --project my-project --region europe-west1 --fallback-type none",
		"| fallback machine types (the workload's alone, no level) | `--fallback-type` |",
		"`fallback instance types` (`fallback machine types` for a Google Cloud workload)",
	} {
		if !strings.Contains(docs["README.md"], w) {
			t.Errorf("README.md lacks %q", w)
		}
	}
	// The list changes after the onboarding now.
	if gone := "can't be changed later"; strings.Contains(docs["README.md"], gone) {
		t.Errorf("README.md still says %q", gone)
	}
}
