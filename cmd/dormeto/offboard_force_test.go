package main

// A forced offboarding through the manager: `dormeto aws workloads offboard --force` sends `force: true` in the operation's
// request (absent without the flag), never to a manager that would ignore it and wake the workload, and says what the
// operation left down in the form `dormeto gcp workloads offboard --force` says its own.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Dormeto/cli/internal/fleet"
)

// foAPI is a fake manager for a forced offboarding: its version (/health), the operations it starts (their input says
// force as a manager that knows it records it), each one's last record by workload, and what it received.
type foAPI struct {
	mu           sync.Mutex
	version      string            // /health's ("" for 0.29.0)
	healthStatus int               // /health refused with this status
	healthReads  int               // the reads of /health
	ignoresForce bool              // a manager before the flag: the operation it starts records no force
	noID         bool              // its 202 names no operation
	noVersion    bool              // /health names no version
	refuseOnly   string            // the refusal (status, refusal) is this workload's alone
	status       int               // a start refused with this status
	refusal      string            // and this body
	ended        map[string]string // workload id -> the rest of its operation's last record (`"status":…`); none: succeeded
	writes       []string          // "METHOD path body"
	opReads      int               // the reads of an operation
}

func (a *foAPI) handler(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	body, _ := io.ReadAll(r.Body)
	path := r.URL.Path
	record := func(id, input, rest string) string {
		target := `{"router":"prod-eu","workloadId":"` + id + `","account":"111111111111","region":"eu-west-1","cloud":"aws"}`
		if strings.HasPrefix(id, "g-") {
			target = `{"router":"gcp-dev","workloadId":"` + id + `","account":"my-project","region":"europe-west1","cloud":"gcp"}`
		}
		return fmt.Sprintf(`{"id":"op-%s","type":"offboard","target":%s,"input":%s,%s}`, id, target, input, rest)
	}
	switch {
	case r.Method == http.MethodGet && path == "/iam/health":
		a.healthReads++
		if a.healthStatus != 0 {
			w.WriteHeader(a.healthStatus)
			io.WriteString(w, `{"error":"internal","message":"down"}`)
			return
		}
		if a.noVersion {
			io.WriteString(w, `{"status":"ok"}`)
			return
		}
		fmt.Fprintf(w, `{"status":"ok","version":%q}`, orString(a.version, "0.29.0"))
	case r.Method == http.MethodGet && path == "/iam/routers":
		io.WriteString(w, `{"routers":[`+bothClouds+`]}`)
	case r.Method == http.MethodPost && path == "/iam/operations":
		a.writes = append(a.writes, r.Method+" "+path+" "+string(body))
		var req struct {
			WorkloadID string
			Force      bool
		}
		_ = json.Unmarshal(body, &req)
		if a.status != 0 && (a.refuseOnly == "" || a.refuseOnly == req.WorkloadID) {
			w.WriteHeader(a.status)
			io.WriteString(w, a.refusal)
			return
		}
		w.WriteHeader(202)
		if a.noID {
			io.WriteString(w, `{"operation":{"type":"offboard","status":"running","input":`+a.input(req.WorkloadID, req.Force)+`,"steps":[]}}`)
			return
		}
		io.WriteString(w, `{"operation":`+record(req.WorkloadID, a.input(req.WorkloadID, req.Force), `"status":"running","steps":[]`)+`}`)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/iam/operations/op-"):
		a.opReads++
		id := strings.TrimPrefix(path, "/iam/operations/op-")
		forced := false
		for _, sent := range a.writes {
			forced = forced || (strings.Contains(sent, `"workloadId":"`+id+`"`) && strings.Contains(sent, `"force":true`))
		}
		io.WriteString(w, record(id, a.input(id, forced), orString(a.ended[id], `"status":"succeeded","steps":[]`)))
	default:
		w.WriteHeader(404)
		io.WriteString(w, `{"error":"not_found","message":"no such route"}`)
	}
}

// input is an offboarding's input as the manager records it: force only when asked, and known.
func (a *foAPI) input(id string, force bool) string {
	if force && !a.ignoresForce {
		return `{"workloadId":"` + id + `","force":true}`
	}
	return `{"workloadId":"` + id + `"}`
}

func runFO(t *testing.T, a *foAPI, tune func(*fleetDeps), args ...string) fleetRan {
	t.Helper()
	return runFleetWith(t, &fakeAPI{custom: a.handler}, "eu-west-1", tune, append([]string{"workloads", "offboard"}, args...)...)
}

// What the manager records of a forced offboarding of a workload that was down, as its docs/operations.md says it.
const (
	foTimes   = `"createdAt":"2026-12-07T10:00:00Z","finishedAt":"2026-12-07T10:00:42Z"`
	foSkipped = `{"name":"locate","status":"done","detail":"Shop ASLEEP"},{"name":"pause","status":"skipped","detail":"forced: it is ASLEEP and is not woken"},{"name":"wait awake","status":"skipped","detail":"forced: it is ASLEEP and is not woken"}`
	foLeftAWS = `"status":"succeeded",` + foTimes + `,"steps":[` + foSkipped + `,{"name":"offboard","status":"done","detail":"rule; left down: instance i-0aaa is stopped: start it; RDS instance shop-db is stopped: start it; on a fallback type: i-0aaa on t3a.medium, its own is t3.medium"}],` +
		`"result":{"left":[{"kind":"instance","id":"i-0aaa","hibernated":false},{"kind":"rds-instance","id":"shop-db"}],"notGivenBack":["instance i-0aaa is stopped: start it","RDS instance shop-db is stopped: start it"],"fallbacks":[{"instance":"i-0aaa","from":"t3.medium","to":"t3a.medium"}]}`
	foLeftGoogle = `"status":"succeeded",` + foTimes + `,"steps":[],"result":{"left":[{"kind":"instance","id":"vm-1","location":"europe-west2-b"},{"kind":"asg","id":"mig-r","location":"europe-west2"},{"kind":"cloudsql-instance","id":"db-1"}],` +
		`"notGivenBack":["autoscaler mig-z (europe-west2-b) is still off: set its mode back to ON"],"fallbacks":[{"instance":"vm-1","from":"e2-small","to":"e2-medium"}]}`
	foLeftOnly   = `"status":"succeeded",` + foTimes + `,"steps":[],"result":{"left":[{"kind":"instance","id":"vm-1","location":"europe-west2-b"}]}`
	foUnrecorded = `"status":"succeeded",` + foTimes + `,"steps":[],"result":{"left":[],"notGivenBack":["what the nap of w-1 stopped is not recorded: see which of its backends and databases run, and at which size"]}`
)

// foYours is the closing sentence of an offboarding whose router could not give something back, the gcp subtree's.
func foYours(workload string) string {
	return "What the router could not give back is yours to change: workload " + workload + " is offboarded, and no rerun reaches it.\n"
}

func foFailed(step, text string) string {
	return fmt.Sprintf(`"status":"failed","error":%q,"steps":[{"name":"locate","status":"done"},{"name":%q,"status":"failed","detail":%q}]`, step+": "+text, step, text)
}

// force is in the request's body only with the flag, as true; the manager's version is read only for it, before the request.
func TestOffboardSendsForceOnlyWithTheFlag(t *testing.T) {
	a := &foAPI{}
	r := runFO(t, a, nil, "prod-eu/w-1", "--yes")
	if want := []string{`POST /iam/operations {"router":"prod-eu","type":"offboard","workloadId":"w-1"}`}; r.exit != 0 || !reflect.DeepEqual(a.writes, want) || a.healthReads != 0 {
		t.Errorf("without: exit %d, writes %q, %d reads of the version, stderr %q", r.exit, a.writes, a.healthReads, r.stderr)
	}
	a = &foAPI{}
	r = runFO(t, a, nil, "prod-eu/w-1", "gcp-dev/g-1", "--yes", "--force", "--concurrency", "1")
	want := []string{`POST /iam/operations {"force":true,"router":"prod-eu","type":"offboard","workloadId":"w-1"}`, `POST /iam/operations {"force":true,"router":"gcp-dev","type":"offboard","workloadId":"g-1"}`}
	if r.exit != 0 || !reflect.DeepEqual(a.writes, want) || a.healthReads != 1 {
		t.Errorf("with: exit %d, writes %q, %d reads of the version, stderr %q", r.exit, a.writes, a.healthReads, r.stderr)
	}
	// Sent only to a version recognised as a number later than 0.28.0: a pre-release counts as its number, a leading v
	// and a +build suffix aside.
	for _, version := range []string{"0.28.1", "0.29.0-dev.1", "v0.29.0", "0.29.0+build.7", "v0.29.0-rc.1+b2", "1.0.0"} {
		a = &foAPI{version: version}
		if r = runFO(t, a, nil, "prod-eu/w-1", "--yes", "--force"); r.exit != 0 || len(a.writes) != 1 {
			t.Errorf("%s: exit %d, writes %q, stderr %q", version, r.exit, a.writes, r.stderr)
		}
	}
}

// A manager of 0.28.0 or earlier ignores force and offboards plainly, which wakes the workload: its version is read first,
// and --force goes only to one whose version is recognised as a number later than 0.28.0. Any other value is refused
// before anything is sent, a dry run's request neither, with the value read; so is a version that cannot be read.
func TestOffboardForceIsNotSentToAManagerThatWouldIgnoreIt(t *testing.T) {
	old := func(version string) string {
		return "--force needs a manager later than 0.28.0 (this one runs " + version + ", which would ignore it and wake the workload): nothing sent\n"
	}
	unknown := func(version string) string {
		return `--force needs a manager later than 0.28.0 (this one's version reads "` + version + `", which is no version's number, and a manager of 0.28.0 or earlier would ignore it and wake the workload): nothing sent` + "\n"
	}
	for version, want := range map[string]string{
		"0.28.0": old("0.28.0"), "0.27.3": old("0.27.3"), "0.28.0-dev.2": old("0.28.0-dev.2"), "0.0.0": old("0.0.0"),
		"v0.28.0": old("v0.28.0"), "0.28.0+build": old("0.28.0+build"), "v0.28.0-dev.2+b1": old("v0.28.0-dev.2+b1"),
		// What is no version's number, the manager's Terraform's "missing" (no manifest) among them.
		"0.28": unknown("0.28"), "0.29": unknown("0.29"), "missing": unknown("missing"), "dev": unknown("dev"), "v": unknown("v"), "latest": unknown("latest"),
		"0.29.0 ": unknown("0.29.0 "), "1.0": unknown("1.0"), "+0.29.0": unknown("+0.29.0"),
	} {
		for _, more := range [][]string{{"--yes"}, {"--dry-run"}, {"--yes", "--json"}} {
			a := &foAPI{version: version, ignoresForce: true}
			r := runFO(t, a, nil, append([]string{"prod-eu/w-1", "prod-eu/w-2", "--force"}, more...)...)
			if r.exit != 1 || len(a.writes) != 0 || r.stderr != want || strings.Contains(r.stdout, "dry run") {
				t.Errorf("%q %v: exit %d, writes %q, stdout %q, stderr %q, want %q", version, more, r.exit, a.writes, r.stdout, r.stderr, want)
			}
		}
	}
	// A manager that names no version: /health without it.
	a := &foAPI{version: " ", ignoresForce: true}
	a.noVersion = true
	if r := runFO(t, a, nil, "prod-eu/w-1", "--force", "--yes"); r.exit != 1 || len(a.writes) != 0 || r.stderr != unknown("") {
		t.Errorf("no version: exit %d, writes %q, stderr %q", r.exit, a.writes, r.stderr)
	}
	a = &foAPI{healthStatus: 500}
	r := runFO(t, a, nil, "prod-eu/w-1", "--force", "--yes")
	if r.exit != 1 || len(a.writes) != 0 || !strings.HasPrefix(r.stderr, "--force: the manager's version is not read (") || !strings.HasSuffix(r.stderr, "), and a manager of 0.28.0 or earlier would ignore it and wake the workload: nothing sent\n") {
		t.Errorf("unread: exit %d, writes %q, stderr %q", r.exit, a.writes, r.stderr)
	}
	// Without the flag an older manager is asked as before.
	a = &foAPI{version: "0.28.0", ignoresForce: true}
	if r = runFO(t, a, nil, "prod-eu/w-1", "--yes"); r.exit != 0 || len(a.writes) != 1 || a.healthReads != 0 {
		t.Errorf("without the flag: exit %d, writes %q, stderr %q", r.exit, a.writes, r.stderr)
	}
}

// What the version cannot tell is caught at the first operation: with --force the first workload's is started alone, and
// one that records no force (or an answer that names no operation) is a plain offboarding, which wakes the workload. It is
// said at once with its id and not followed, the other workloads are not started, exit 1; --json keeps it in its array.
func TestOffboardForceStopsAtTheFirstOperationThatDidNotTakeIt(t *testing.T) {
	const first = `POST /iam/operations {"force":true,"router":"prod-eu","type":"offboard","workloadId":"w-1"}`
	notTaken := "✗ prod-eu/w-1: the manager did not take --force: operation op-w-1 offboards without it and wakes the workload first; follow it: dormeto aws operations watch op-w-1\n"
	rest := "✗ prod-eu/w-2: not started: the manager did not take --force for prod-eu/w-1\n✗ prod-eu/w-3: not started: the manager did not take --force for prod-eu/w-1\n"
	for _, concurrency := range []string{"1", "4", "20"} {
		a := &foAPI{ignoresForce: true}
		r := runFO(t, a, nil, "prod-eu/w-1", "prod-eu/w-2", "prod-eu/w-3", "--force", "--yes", "--concurrency", concurrency)
		lines := strings.SplitAfter(r.stderr, "\n")
		slices.Sort(lines)
		if r.exit != 1 || !reflect.DeepEqual(a.writes, []string{first}) || a.opReads != 0 || strings.Join(lines, "") != notTaken+rest || r.stdout != "" {
			t.Errorf("--concurrency %s: exit %d, writes %q, %d reads of the operation, stdout %q, stderr %q", concurrency, r.exit, a.writes, a.opReads, r.stdout, r.stderr)
		}
	}
	// --json: the operation the manager started stays in the array.
	a := &foAPI{ignoresForce: true}
	r := runFO(t, a, nil, "prod-eu/w-1", "prod-eu/w-2", "--force", "--yes", "--json")
	var ops []fleet.Operation
	if err := json.Unmarshal([]byte(r.stdout), &ops); err != nil || r.exit != 1 || len(ops) != 1 || ops[0].ID != "op-w-1" || ops[0].Status != "running" || !reflect.DeepEqual(a.writes, []string{first}) {
		t.Errorf("--json: exit %d, %v, stdout %q, writes %q, stderr %q", r.exit, err, r.stdout, a.writes, r.stderr)
	}
	if !strings.HasPrefix(r.stderr, notTaken) {
		t.Errorf("--json: stderr %q", r.stderr)
	}
	// An answer that names no operation cannot be checked nor followed: the same stop.
	a = &foAPI{noID: true}
	r = runFO(t, a, nil, "prod-eu/w-1", "prod-eu/w-2", "--force", "--yes")
	want := "✗ prod-eu/w-1: --force is not confirmed: the manager's answer names no operation, and it may have started an offboarding without it, which wakes the workload: dormeto aws operations list --running\n" +
		"✗ prod-eu/w-2: not started: the manager did not take --force for prod-eu/w-1\n"
	if r.exit != 1 || !reflect.DeepEqual(a.writes, []string{first}) || r.stderr != want {
		t.Errorf("no id: exit %d, writes %q, stderr %q", r.exit, a.writes, r.stderr)
	}
	// A first workload the manager refuses stops nothing: the next one's operation is the one checked.
	a = &foAPI{refuseOnly: "w-1", status: 409, refusal: `{"error":"conflict","message":"another operation holds it","operationId":"op-9"}`}
	r = runFO(t, a, nil, "prod-eu/w-1", "prod-eu/w-2", "--force", "--yes")
	if r.exit != 1 || len(a.writes) != 2 || !strings.Contains(r.stdout, "✓ prod-eu/w-2: offboard succeeded") {
		t.Errorf("refused first: exit %d, writes %q, stdout %q, stderr %q", r.exit, a.writes, r.stdout, r.stderr)
	}
	// One that took it: every workload is started and followed.
	a = &foAPI{}
	if r = runFO(t, a, nil, "prod-eu/w-1", "prod-eu/w-2", "prod-eu/w-3", "--force", "--yes"); r.exit != 0 || len(a.writes) != 3 || strings.Count(r.stdout, "offboard succeeded") != 3 {
		t.Errorf("taken: exit %d, writes %q, stdout %q, stderr %q", r.exit, a.writes, r.stdout, r.stderr)
	}
}

// What a forced offboarding left is said under its line, as `dormeto gcp workloads offboard --force` says its own: the
// backends left down, each sentence of what is to put back, and the instances still on a fallback type.
func TestOffboardForceSaysWhatWasLeftDown(t *testing.T) {
	a := &foAPI{ended: map[string]string{"w-1": foLeftAWS}}
	r := runFO(t, a, nil, "prod-eu/w-1", "--force", "--yes")
	want := "started offboard op-w-1 for prod-eu/w-1\n" +
		"✓ prod-eu/w-1: offboard succeeded in 42s\n" +
		"  left down: instance i-0aaa, rds-instance shop-db\n" +
		"  ! instance i-0aaa is stopped: start it\n" +
		"  ! RDS instance shop-db is stopped: start it\n" +
		"  instance i-0aaa is on t3a.medium, its own is t3.medium: it keeps t3a.medium until you change it by hand\n"
	if r.exit != 1 || r.stdout != want || !strings.HasSuffix(r.stderr, "\n"+foYours("prod-eu/w-1")) {
		t.Errorf("AWS: exit %d, stdout %q, want %q, stderr %q", r.exit, r.stdout, want, r.stderr)
	}
	if !strings.Contains(r.stderr, "– pause (skipped)") || !strings.Contains(r.stderr, "– wait awake (skipped)") {
		t.Errorf("the steps skipped are not said: %q", r.stderr)
	}
	// A Google Cloud workload's, through the manager: its backends with their zone or region, its VMs.
	a = &foAPI{ended: map[string]string{"g-1": foLeftGoogle}}
	r = runFO(t, a, nil, "gcp-dev/g-1", "--force", "--yes")
	want = "started offboard op-g-1 for gcp-dev/g-1\n" +
		"✓ gcp-dev/g-1: offboard succeeded in 42s\n" +
		"  left down: instance vm-1 (europe-west2-b), asg mig-r (europe-west2), cloudsql-instance db-1\n" +
		"  ! autoscaler mig-z (europe-west2-b) is still off: set its mode back to ON\n" +
		"  VM vm-1 is on e2-medium, its own is e2-small: it keeps e2-medium until you change it by hand\n"
	if r.exit != 1 || r.stdout != want || r.stderr != foYours("gcp-dev/g-1") {
		t.Errorf("Google Cloud: exit %d, stdout %q, want %q, stderr %q", r.exit, r.stdout, want, r.stderr)
	}
	// Backends left down and nothing the router could not give back: exit 0 and no closing sentence, as the gcp subtree's.
	a = &foAPI{ended: map[string]string{"g-1": foLeftOnly}}
	r = runFO(t, a, nil, "gcp-dev/g-1", "--force", "--yes")
	if want := "✓ gcp-dev/g-1: offboard succeeded in 42s\n  left down: instance vm-1 (europe-west2-b)\n"; r.exit != 0 || !strings.HasSuffix(r.stdout, want) || r.stderr != "" {
		t.Errorf("left only: exit %d, stdout %q, stderr %q", r.exit, r.stdout, r.stderr)
	}
	// A nap that recorded nothing: the router's one sentence, and no list.
	a = &foAPI{ended: map[string]string{"w-1": foUnrecorded}}
	r = runFO(t, a, nil, "prod-eu/w-1", "--force", "--yes")
	if want := "✓ prod-eu/w-1: offboard succeeded in 42s\n  ! what the nap of w-1 stopped is not recorded: see which of its backends and databases run, and at which size\n"; r.exit != 1 || !strings.HasSuffix(r.stdout, want) || strings.Contains(r.stdout, "left down") || r.stderr != foYours("prod-eu/w-1") {
		t.Errorf("unrecorded: exit %d, stdout %q, stderr %q", r.exit, r.stdout, r.stderr)
	}
	// One found awake, and an offboarding without force, leave nothing: the line alone, exit 0.
	for _, args := range [][]string{{"--force"}, {}} {
		a = &foAPI{}
		r = runFO(t, a, nil, append([]string{"prod-eu/w-1", "--yes"}, args...)...)
		if r.exit != 0 || !strings.HasSuffix(r.stdout, "offboard succeeded in 0s\n") || strings.Contains(r.stderr, "yours to change") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, r.exit, r.stdout, r.stderr)
		}
	}
	// Several: each one's lines under its own.
	a = &foAPI{ended: map[string]string{"w-1": foLeftAWS, "g-1": foLeftGoogle}}
	r = runFO(t, a, nil, "prod-eu/w-1", "gcp-dev/g-1", "--force", "--yes")
	for _, block := range []string{
		"✓ prod-eu/w-1: offboard succeeded in 42s\n  left down: instance i-0aaa, rds-instance shop-db\n  ! instance i-0aaa is stopped: start it\n",
		"✓ gcp-dev/g-1: offboard succeeded in 42s\n  left down: instance vm-1 (europe-west2-b), asg mig-r (europe-west2), cloudsql-instance db-1\n  ! autoscaler mig-z",
	} {
		if r.exit != 1 || !strings.Contains(r.stdout, block) {
			t.Errorf("several: exit %d, stdout %q lacks %q", r.exit, r.stdout, block)
		}
	}
	// Each one's closing sentence, at the end, in the targets' order.
	if want := foYours("prod-eu/w-1") + foYours("gcp-dev/g-1"); !strings.HasSuffix(r.stderr, want) {
		t.Errorf("several: stderr %q, want it to end with %q", r.stderr, want)
	}
	// One that left something and one that failed: both said, exit 1.
	a = &foAPI{ended: map[string]string{"w-1": foLeftAWS, "w-2": foFailed("offboard", "cannot offboard w-2: it is WAKING, try again once it is done")}}
	r = runFO(t, a, nil, "prod-eu/w-1", "prod-eu/w-2", "--force", "--yes")
	if r.exit != 1 || !strings.HasSuffix(r.stderr, foYours("prod-eu/w-1")) || !strings.Contains(r.stderr, "✗ prod-eu/w-2: offboard failed at offboard") {
		t.Errorf("one left, one failed: exit %d, stderr %q", r.exit, r.stderr)
	}
}

// --json prints the operations as the manager last said them: result and input.force with them; the lines on stderr.
func TestOffboardForceJSONCarriesTheResult(t *testing.T) {
	a := &foAPI{ended: map[string]string{"w-1": foLeftAWS}}
	r := runFO(t, a, nil, "prod-eu/w-1", "--force", "--yes", "--json")
	var ops []struct {
		Input  struct{ Force bool }
		Result fleet.OffboardResult
		Steps  []fleet.OperationStep
	}
	if err := json.Unmarshal([]byte(r.stdout), &ops); err != nil || r.exit != 1 || len(ops) != 1 || !strings.HasSuffix(r.stderr, "\n"+foYours("prod-eu/w-1")) {
		t.Fatalf("exit %d, %v, stdout %q, stderr %q", r.exit, err, r.stdout, r.stderr)
	}
	want := fleet.OffboardResult{Left: []fleet.LeftBackend{{Kind: "instance", ID: "i-0aaa"}, {Kind: "rds-instance", ID: "shop-db"}},
		NotGivenBack: []string{"instance i-0aaa is stopped: start it", "RDS instance shop-db is stopped: start it"},
		Fallbacks:    []fleet.FallbackOn{{Instance: "i-0aaa", From: "t3.medium", To: "t3a.medium"}}}
	if !ops[0].Input.Force || !reflect.DeepEqual(ops[0].Result, want) || ops[0].Steps[1].Detail != "forced: it is ASLEEP and is not woken" {
		t.Errorf("%+v", ops[0])
	}
	// What the router recorded of a backend at its nap stays in the JSON, as the manager sent it.
	if !strings.Contains(compactJSON(t, r.stdout), `{"kind":"instance","id":"i-0aaa","hibernated":false}`) {
		t.Errorf("the record is not the manager's: %s", r.stdout)
	}
	if !strings.Contains(r.stderr, "✓ prod-eu/w-1: offboard succeeded in 42s\n  left down: instance i-0aaa, rds-instance shop-db\n  ! instance i-0aaa is stopped: start it\n") {
		t.Errorf("stderr %q", r.stderr)
	}
}

// Each failure is printed as an operation's is: the step and the manager's words, with the operation. One that failed at
// its wait for the wake, without force, is offered --force in the gcp subtree's words.
func TestOffboardSaysEachFailureOfAForcedOffboarding(t *testing.T) {
	const offer = "Offboard it anyway with --force: its backends are then left down.\n"
	for _, c := range []struct {
		step, text string
		force      bool
		offered    bool
	}{
		{"offboard", "cannot offboard w-1: it is WAKING, try again once it is done", true, false},
		{"offboard", "cannot offboard w-1: it is no longer ASLEEP but WAKING, try again", true, false},
		{"offboard", "offboard of w-1 incomplete: workload configuration: kept, it is WAKING: a wake started while it was offboarded; done already: rule; offboard it again once it is done, which finishes it", true, false},
		{"offboard", "router prod-eu is older than 0.46.0: upgrade it to offboard with force", true, false},
		{"wait awake", "still FAILED after the wake timeout; fix that and try again, or offboard with force, which leaves its backends down", false, true},
		// Another step's failure offers nothing.
		{"locate", "workload w-1 was written by Terraform", false, false},
	} {
		a := &foAPI{ended: map[string]string{"w-1": foFailed(c.step, c.text)}}
		args := []string{"prod-eu/w-1", "--yes"}
		if c.force {
			args = append(args, "--force")
		}
		r := runFO(t, a, nil, args...)
		line := "✗ prod-eu/w-1: offboard failed at " + c.step + ": " + c.text + " (operation op-w-1)\n"
		want := line
		if c.offered {
			want += offer
		}
		if r.exit != 1 || !strings.HasSuffix(r.stderr, want) || strings.Contains(r.stderr, offer) != c.offered {
			t.Errorf("%s: exit %d, stderr %q, want it to end with %q", c.text, r.exit, r.stderr, want)
		}
	}
	// The gcp subtree's words: its refusal of a failed wake ends with the same sentence (fleet.OfferForce, said by both).
	if fleet.OfferForce+"\n" != offer {
		t.Errorf("the offer is %q", fleet.OfferForce)
	}
}

// What the manager refuses at the request is printed for its workload, the others go on.
func TestOffboardSaysTheManagersRefusalOfAForcedOffboarding(t *testing.T) {
	for _, c := range []struct {
		status        int
		code, message string
	}{
		{409, "conflict", "router prod-eu is older than 0.46.0: upgrade it to offboard with force"},
		{400, "bad_request", "force: must be true or false"},
	} {
		a := &foAPI{status: c.status, refusal: fmt.Sprintf(`{"error":%q,"message":%q}`, c.code, c.message)}
		r := runFO(t, a, nil, "prod-eu/w-1", "--force", "--yes", "--json")
		if r.exit != 1 || !strings.Contains(r.stderr, "✗ prod-eu/w-1: ") || !strings.Contains(r.stderr, c.message) || strings.TrimSpace(r.stdout) != "[]" {
			t.Errorf("%d: exit %d, stdout %q, stderr %q", c.status, r.exit, r.stdout, r.stderr)
		}
	}
}

// The question of a forced offboarding says the backends stay down; --yes, --dry-run and a declined question are the command's.
func TestOffboardForceQuestionSaysTheBackendsStayDown(t *testing.T) {
	a := &foAPI{}
	r := runFO(t, a, askingTerminal(false), "prod-eu/w-1", "--force")
	if want := "  prod-eu/w-1\nOffboard 1 workload with --force (one that is not awake is not woken: its backends stay down)? [y/N]\nnot confirmed: nothing sent\n"; r.exit != 0 || len(a.writes) != 0 || r.stdout != want {
		t.Errorf("exit %d, writes %q, stdout %q", r.exit, a.writes, r.stdout)
	}
	r = runFO(t, a, askingTerminal(false), "prod-eu/w-1", "prod-eu/w-2", "--force")
	if !strings.Contains(r.stdout, "Offboard 2 workloads with --force (one that is not awake is not woken: its backends stay down)? [y/N]\n") {
		t.Errorf("two: stdout %q", r.stdout)
	}
	if r = runFO(t, a, nil, "prod-eu/w-1", "--force"); r.exit != 2 || len(a.writes) != 0 || !strings.Contains(r.stderr, "--yes") {
		t.Errorf("no terminal: exit %d, writes %q, stderr %q", r.exit, a.writes, r.stderr)
	}
	r = runFO(t, a, nil, "prod-eu/w-1", "--force", "--dry-run")
	if want := "dry run: prod-eu/w-1: would POST /iam/operations, nothing sent\n" + `  {"force":true,"router":"prod-eu","type":"offboard","workloadId":"w-1"}` + "\n"; r.exit != 0 || len(a.writes) != 0 || r.stdout != want {
		t.Errorf("dry run: exit %d, writes %q, stdout %q, stderr %q", r.exit, a.writes, r.stdout, r.stderr)
	}
	// Without the flag the question is the one it was.
	if r = runFO(t, a, askingTerminal(false), "prod-eu/w-1"); !strings.Contains(r.stdout, "Offboard 1 workload? [y/N]\n") {
		t.Errorf("plain: stdout %q", r.stdout)
	}
}

// --force is one flag on both subtrees, said alike: a workload that does not come awake is offboarded anyway, its backends
// left down, and what is left is named.
func TestBothWorkloadsOffboardHaveForce(t *testing.T) {
	for command, want := range map[string]string{
		"aws": "--force offboard a workload that is not awake anyway, without waking it, leaving its backends down, and name what is left to put back",
		"gcp": "--force offboard a workload that cannot wake anyway, leaving its backends down, and name what cannot be removed",
	} {
		out, _, code := executed(t, build{}, command, "workloads", "offboard", "--help")
		if line := strings.Join(strings.Fields(helpLine(out, "--force")), " "); code != 0 || line != want {
			t.Errorf("%s: %d, %q, want %q", command, code, line, want)
		}
		long, _, _ := strings.Cut(strings.Join(strings.Fields(out), " "), " Usage: ")
		for _, said := range []string{"--force offboards it anyway and leaves its backends down", "WAKING", "NAPPING", "with or without it"} {
			if !strings.Contains(long, said) {
				t.Errorf("%s: the help's text lacks %q:\n%s", command, said, long)
			}
		}
	}
	// What could not be given back ends the aws command as it ends the gcp one: exit 1.
	out, _, _ := executed(t, build{}, "aws", "workloads", "offboard", "--help")
	flat := strings.Join(strings.Fields(out), " ")
	if !strings.Contains(flat, "is printed with a ! and the command exits 1: it is yours to change, as the workload is offboarded and no rerun reaches it") {
		t.Errorf("the aws help does not say the exit of what is not given back:\n%s", flat)
	}
	// A wake or a nap in flight is an AWS router's refusal: a Google Cloud router offboards with force in any state.
	if want := "On AWS --force passes no wake or nap in flight: a workload still WAKING or NAPPING is refused, with or without it, until that ends; on Google Cloud the router offboards it with --force in any state, waking or napping too."; !strings.Contains(flat, want) {
		t.Errorf("the aws help lacks %q:\n%s", want, flat)
	}
	// No other command of the manager's starts an offboarding.
	for _, command := range [][]string{{"aws", "workloads", "exclude"}, {"aws", "routers", "uninstall"}} {
		if _, errs, code := executed(t, build{}, append(command, "--force", "--help")...); code != 2 || !strings.Contains(errs, "unknown flag: --force") {
			t.Errorf("%v: %d %q", command, code, errs)
		}
	}
}

// The README and the CHANGELOG say the flag in the words the command prints.
func TestTheDocsSayTheForcedOffboardingInTheCodesWords(t *testing.T) {
	for _, file := range []string{"README.md", "CHANGELOG.md"} {
		b, err := os.ReadFile("../../" + file)
		if err != nil {
			t.Fatal(err)
		}
		flat := strings.Join(strings.Fields(string(b)), " ")
		for _, w := range []string{
			"dormeto aws workloads offboard prod-eu/w-1 --force",
			strings.TrimSuffix(forceManagerText("0.28.0").Error(), ": nothing sent"),
			strings.TrimSuffix(forceUnknownManagerText("missing").Error(), ": nothing sent"),
			fmt.Sprintf(offboardForcedQuestion, "1 workload"),
			fleet.OfferForce,
			fleet.NotGivenBackEnd("<router>/<workload>"),
			"is printed with a `!` and the command exits 1: it is yours to change, as the workload is offboarded and no rerun reaches it",
			"`left down: instance i-0aaa, rds-instance shop-db`", "`! instance i-0aaa is stopped: start it`",
			"`instance i-0aaa is on t3a.medium, its own is t3.medium: it keeps t3a.medium until you change it by hand`",
			"router <name> is older than 0.46.0: upgrade it to offboard with force",
			"On AWS a wake or a nap in flight is refused, with or without it (`cannot offboard <id>: it is WAKING, try again once it is done`); on Google Cloud the router offboards a workload with `--force` in any state, waking or napping too",
		} {
			if !strings.Contains(flat, w) {
				t.Errorf("%s lacks %q", file, w)
			}
		}
		// --force goes to no manager whose version is not recognised.
		if gone := "no release's number is asked"; strings.Contains(flat, gone) {
			t.Errorf("%s still says %q", file, gone)
		}
		// The refusal of a wake or a nap in flight is not said of both clouds.
		if gone := "A wake or a nap in flight is refused, with or without it"; strings.Contains(flat, gone) {
			t.Errorf("%s still says %q", file, gone)
		}
	}
}
