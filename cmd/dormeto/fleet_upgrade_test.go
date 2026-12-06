package main

// `dormeto aws routers upgrade` against the fake manager API: the plan, the confirmation, what is started, what is printed
// and the exit codes.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// operations answers POST /iam/operations (202, or 409 for a router in startErr) and GET /iam/operations/<id>.
func (f *fakeAPI) operations(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet {
		id := strings.TrimPrefix(r.URL.Path, "/iam/operations/")
		if f.readStatus != 0 {
			w.WriteHeader(f.readStatus)
			io.WriteString(w, `{"error":"forbidden","message":"not yours"}`)
			return
		}
		switch f.endWith {
		case "failed":
			fmt.Fprintf(w, `{"id":%q,"type":"upgrade-router","status":"failed","steps":[{"name":"backup","status":"done"},{"name":"update-stack","status":"failed","detail":"role missing"}]}`, id)
		case "running":
			fmt.Fprintf(w, `{"id":%q,"type":"upgrade-router","status":"running","steps":[]}`, id)
		default:
			fmt.Fprintf(w, `{"id":%q,"type":"upgrade-router","status":"succeeded","steps":[]}`, id)
		}
		return
	}
	body, _ := io.ReadAll(r.Body)
	var req struct{ Router string }
	_ = json.Unmarshal(body, &req)
	f.mu.Lock()
	f.posted = append(f.posted, string(body))
	f.mu.Unlock()
	if answer := f.startAnswer[req.Router]; answer != "" {
		status, body, _ := strings.Cut(answer, " ")
		code, _ := strconv.Atoi(status)
		w.WriteHeader(code)
		io.WriteString(w, body)
		return
	}
	if msg := f.startErr[req.Router]; msg != "" {
		w.WriteHeader(409)
		fmt.Fprintf(w, `{"error":"conflict","message":%q,"operationId":"op-x"}`, msg)
		return
	}
	w.WriteHeader(202)
	fmt.Fprintf(w, `{"operation":{"id":"op-%s","type":"upgrade-router","status":"running","steps":[]}}`, req.Router)
}

const upgradeRouters = `{"routers":[
 {"name":"r1","region":"eu-west-1","account":"1","source":"manager","version":"0.29.0"},
 {"name":"r2","region":"eu-west-1","account":"1","source":"manager","version":"0.28.0"},
 {"name":"r3","region":"eu-west-1","account":"1","source":"manager","version":"0.30.0"},
 {"name":"tf","region":"eu-west-1","source":"terraform","version":"0.20.0"}
],"available":{"version":"0.30.0"}}`

func withTerminal(answer bool, asked *[]string) func(*fleetDeps) {
	return func(d *fleetDeps) {
		d.terminal = func(io.Reader) bool { return true }
		d.confirm = func(_ context.Context, _ io.Reader, _ io.Writer, q string) (bool, error) {
			*asked = append(*asked, q)
			return answer, nil
		}
	}
}

func TestUpgradeWithoutTerminalNorYesExits2AfterThePlanAndStartsNothing(t *testing.T) {
	api := &fakeAPI{routers: upgradeRouters}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "--all")
	if r.exit != 2 || len(api.posted) != 0 {
		t.Fatalf("exit %d, posted %v, stderr %q", r.exit, api.posted, r.stderr)
	}
	if !strings.Contains(r.stdout, "2 routers to upgrade to 0.30.0") || !strings.Contains(r.stderr, "--yes") {
		t.Errorf("stdout %q, stderr %q", r.stdout, r.stderr)
	}
}

func TestUpgradeDryRunPrintsThePlanAndStartsNothing(t *testing.T) {
	api := &fakeAPI{routers: upgradeRouters}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "--all", "--dry-run")
	t.Logf("\n%s", r.stdout)
	if r.exit != 0 || len(api.posted) != 0 {
		t.Fatalf("exit %d, posted %v, stderr %q", r.exit, api.posted, r.stderr)
	}
	for _, w := range []string{"r1  0.29.0 → 0.30.0", "r2  0.28.0 → 0.30.0", "2 skipped", "r3  up to date", "written in Terraform"} {
		if !strings.Contains(r.stdout, w) {
			t.Errorf("stdout lacks %q", w)
		}
	}
}

func TestUpgradeYesStartsThePlannedRoutersOnly(t *testing.T) {
	api := &fakeAPI{routers: upgradeRouters}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "r1", "r1", "r3", "--name", "r*", "--yes")
	t.Logf("\n%s", r.stdout)
	if r.exit != 0 || len(api.posted) != 1 || api.posted[0] != `{"router":"r1","type":"upgrade-router"}` {
		t.Fatalf("exit %d, posted %v, stderr %q", r.exit, api.posted, r.stderr)
	}
	if !strings.Contains(r.stdout, "✓ r1 0.29.0 → 0.30.0 in ") || !strings.Contains(r.stdout, "1 upgraded") {
		t.Errorf("stdout %q", r.stdout)
	}
}

func TestUpgradeBadArgumentsExit2(t *testing.T) {
	for _, args := range [][]string{
		{"routers", "upgrade"},
		{"routers", "upgrade", "--all", "r1"},
		{"routers", "upgrade", "nope", "--yes"},
		{"routers", "upgrade", "--all", "--concurrency", "0"},
		{"routers", "upgrade", "--all", "--concurrency", "21"},
		{"routers", "upgrade", "--all", "--timeout", "0s"},
	} {
		api := &fakeAPI{routers: upgradeRouters}
		r := runFleet(t, api, "eu-west-1", args...)
		if r.exit != 2 || len(api.posted) != 0 || r.stderr == "" {
			t.Errorf("%v: exit %d, posted %v, stderr %q", args, r.exit, api.posted, r.stderr)
		}
	}
}

func TestUpgradeAsksOnATerminal(t *testing.T) {
	var asked []string
	api := &fakeAPI{routers: upgradeRouters}
	r := runFleetWith(t, api, "eu-west-1", withTerminal(true, &asked), "routers", "upgrade", "--all")
	if r.exit != 0 || len(api.posted) != 2 || len(asked) != 1 || asked[0] != "Upgrade 2 routers to 0.30.0?" {
		t.Fatalf("exit %d, posted %v, asked %q, stderr %q", r.exit, api.posted, asked, r.stderr)
	}
	asked, api = nil, &fakeAPI{routers: upgradeRouters}
	r = runFleetWith(t, api, "eu-west-1", withTerminal(false, &asked), "routers", "upgrade", "--all")
	if r.exit != 0 || len(api.posted) != 0 || !strings.Contains(r.stdout, "not confirmed: nothing started") {
		t.Errorf("declined: exit %d, posted %v, stderr %q", r.exit, api.posted, r.stderr)
	}
}

func TestUpgradeNothingToUpgradeStartsNothingAndExits0(t *testing.T) {
	api := &fakeAPI{routers: upgradeRouters}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "r3", "tf") // no --yes needed: nothing to confirm
	if r.exit != 0 || len(api.posted) != 0 || !strings.Contains(r.stdout, "nothing to upgrade") {
		t.Errorf("exit %d, posted %v, stdout %q, stderr %q", r.exit, api.posted, r.stdout, r.stderr)
	}
}

func TestUpgradeFailedExits1WithTheStepAndOperation(t *testing.T) {
	api := &fakeAPI{routers: upgradeRouters, endWith: "failed"}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "r1", "--yes")
	if r.exit != 1 || !strings.Contains(r.stdout, "✗ r1: update-stack: role missing (operation op-r1)") {
		t.Errorf("exit %d, stdout %q, stderr %q", r.exit, r.stdout, r.stderr)
	}
}

func TestUpgradeRefusedStartCountsAsFailed(t *testing.T) {
	api := &fakeAPI{routers: upgradeRouters, startErr: map[string]string{"r1": "an operation already runs on router r1"}}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "r1", "r2", "--yes")
	if r.exit != 1 || !strings.Contains(r.stdout, "✗ r1: an operation already runs on router r1") || !strings.Contains(r.stdout, "✓ r2") {
		t.Errorf("exit %d, stdout %q, stderr %q", r.exit, r.stdout, r.stderr)
	}
}

func TestUpgradeJSONResultOnStdoutPlanAndProgressOnStderr(t *testing.T) {
	api := &fakeAPI{routers: upgradeRouters}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "--all", "--yes", "--json")
	var got struct {
		Available string
		Upgraded  []struct{ Router, From, To, Operation, Status string }
		Skipped   []struct{ Router, Reason string }
	}
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil {
		t.Fatalf("%v: %q", err, r.stdout)
	}
	if r.exit != 0 || got.Available != "0.30.0" || len(got.Upgraded) != 2 || got.Upgraded[0].Status != "succeeded" || got.Upgraded[0].Operation != "op-r1" || len(got.Skipped) != 2 {
		t.Errorf("exit %d, %+v", r.exit, got)
	}
	if !strings.Contains(r.stderr, "2 routers to upgrade to 0.30.0") || !strings.Contains(r.stderr, "✓ r1") {
		t.Errorf("stderr %q", r.stderr)
	}
}

func TestUpgradeNoVersionAvailableExits1(t *testing.T) {
	api := &fakeAPI{routers: `{"routers":[{"name":"r1","version":"0.29.0"}]}`}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "--all", "--yes")
	if r.exit != 1 || !strings.Contains(r.stderr, "names no router version to upgrade to") || len(api.posted) != 0 {
		t.Errorf("exit %d, stderr %q", r.exit, r.stderr)
	}
}

func TestUpgradeTimeoutStopsFollowingAndExits1(t *testing.T) {
	api := &fakeAPI{routers: upgradeRouters, endWith: "running"}
	r := runFleetWith(t, api, "eu-west-1", func(d *fleetDeps) {
		var fire context.CancelFunc // the deadline, fired once the upgrade is started and followed
		d.timeout = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
			ctx, fire = context.WithCancel(ctx)
			return ctx, fire
		}
		d.sleep = func(ctx context.Context, _ time.Duration) error { fire(); <-ctx.Done(); return ctx.Err() }
	}, "routers", "upgrade", "r1", "--yes", "--timeout", "50ms")
	if r.exit != 1 || len(api.posted) != 1 {
		t.Fatalf("exit %d, posted %v, stderr %q", r.exit, api.posted, r.stderr)
	}
	for _, w := range []string{"timeout of 50ms reached", "1 still running", "the started upgrades go on in the manager: follow them in its Operations view"} {
		if !strings.Contains(r.stdout+r.stderr, w) {
			t.Errorf("output lacks %q: %q %q", w, r.stdout, r.stderr)
		}
	}
	if strings.Contains(r.stderr, "exit code") {
		t.Errorf("stderr %q", r.stderr)
	}
}

func TestUpgradeFailedWithAnOperationUnreadHintsAtTheOperationsView(t *testing.T) {
	api := &fakeAPI{routers: upgradeRouters, readStatus: 403}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "r1", "--yes")
	hint := "the started upgrades go on in the manager: follow them in its Operations view"
	if r.exit != 1 || !strings.Contains(r.stdout+r.stderr, "cannot read the operation: not yours") || !strings.Contains(r.stderr, hint) {
		t.Errorf("exit %d, stdout %q, stderr %q", r.exit, r.stdout, r.stderr)
	}
}

func TestUpgradeFailedHintComesAfterTheSummary(t *testing.T) {
	api := &fakeAPI{routers: upgradeRouters, readStatus: 403}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "r1", "--yes")
	summary := strings.Index(r.stderr, "1 unknown")
	hint := strings.Index(r.stderr, "follow them in its Operations view")
	if r.exit != 1 || summary < 0 || hint < summary {
		t.Errorf("exit %d, stderr %q", r.exit, r.stderr)
	}
}

const mixedUpgradeRouters = `{"routers":[
 {"name":"r1","cloud":"aws","region":"eu-west-1","account":"1","source":"manager","version":"0.29.0"},
 {"name":"dmtr-dormeto-dev-europe-west2","cloud":"gcp","region":"europe-west2","account":"dormeto-dev","source":"cli","version":"0.39.0"},
 {"name":"dmtr-other-us-east1","cloud":"gcp","region":"us-east1","account":"other","source":"cli","version":"0.39.0"}
],"available":{"version":"0.40.0"}}`

func TestUpgradeAllOnAMixedFleetUpgradesTheAWSOnesAndSkipsEachGoogleCloudRouter(t *testing.T) {
	api := &fakeAPI{routers: mixedUpgradeRouters}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "--all", "--yes")
	t.Logf("\n%s", r.stdout)
	if r.exit != 0 || len(api.posted) != 1 || api.posted[0] != `{"router":"r1","type":"upgrade-router"}` {
		t.Fatalf("exit %d, posted %v, stderr %q", r.exit, api.posted, r.stderr)
	}
	for _, want := range []string{
		"1 router to upgrade to 0.40.0", "2 skipped", "✓ r1 0.29.0 → 0.40.0 in ",
		"dmtr-dormeto-dev-europe-west2 a Google Cloud router: upgrade it with dormeto gcp routers install --project dormeto-dev --region europe-west2 --version 0.40.0",
		"dmtr-other-us-east1 a Google Cloud router: upgrade it with dormeto gcp routers install --project other --region us-east1 --version 0.40.0",
	} {
		if !strings.Contains(strings.Join(strings.Fields(r.stdout), " "), want) {
			t.Errorf("stdout lacks %q", want)
		}
	}
}

func TestUpgradeOfOnlyGoogleCloudRoutersStartsNothing(t *testing.T) {
	api := &fakeAPI{routers: mixedUpgradeRouters}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "dmtr-other-us-east1", "--yes")
	if r.exit != 0 || len(api.posted) != 0 || !strings.Contains(r.stdout, "nothing to upgrade") || !strings.Contains(r.stdout, "dormeto gcp routers install --project other --region us-east1 --version 0.40.0") {
		t.Errorf("exit %d, posted %v, stdout %q, stderr %q", r.exit, api.posted, r.stdout, r.stderr)
	}
}

// A manager that says, for each Google Cloud router that answered, whether it upgrades it (`upgrade`): one it can, one
// whose project has not allowed it, one up to date, and one that did not answer (no verdict).
const verdictUpgradeRouters = `{"routers":[
 {"name":"r1","cloud":"aws","region":"eu-west-1","account":"1","source":"manager","version":"0.44.0"},
 {"name":"dmtr-can-europe-west1","cloud":"gcp","region":"europe-west1","account":"can","source":"cli","version":"0.44.0","upgrade":{"possible":true,"to":"0.45.0"}},
 {"name":"dmtr-closed-europe-west1","cloud":"gcp","region":"europe-west1","account":"closed","source":"cli","version":"0.44.0","upgrade":{"possible":false,"reason":"upgrade-not-granted","text":"This router's project has not allowed upgrades from the manager: dormeto gcp routers install --project closed --region europe-west1 --version 0.45.0 --with upgrades"}},
 {"name":"dmtr-same-europe-west1","cloud":"gcp","region":"europe-west1","account":"same","source":"cli","version":"0.45.0","upgrade":{"possible":false,"reason":"up-to-date"}},
 {"name":"dmtr-silent-us-east1","cloud":"gcp","region":"us-east1","account":"silent","source":"cli","version":"0.44.0"}
],"available":{"version":"0.45.0"}}`

const notGrantedText = "This router's project has not allowed upgrades from the manager: dormeto gcp routers install --project closed --region europe-west1 --version 0.45.0 --with upgrades"

func TestUpgradeAllUpgradesTheGoogleCloudRoutersTheManagerCanAndSkipsTheOthersWithItsSentence(t *testing.T) {
	api := &fakeAPI{routers: verdictUpgradeRouters}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "--all", "--yes", "--concurrency", "1")
	t.Logf("\n%s", r.stdout)
	if r.exit != 0 || len(api.posted) != 2 || api.posted[0] != `{"router":"r1","type":"upgrade-router"}` || api.posted[1] != `{"router":"dmtr-can-europe-west1","type":"upgrade-router"}` {
		t.Fatalf("exit %d, posted %v, stderr %q", r.exit, api.posted, r.stderr)
	}
	flat := strings.Join(strings.Fields(r.stdout), " ")
	for _, want := range []string{
		"2 routers to upgrade to 0.45.0", "dmtr-can-europe-west1 0.44.0 → 0.45.0", "3 skipped",
		"dmtr-closed-europe-west1 " + notGrantedText,
		"dmtr-same-europe-west1 up to date",
		"dmtr-silent-us-east1 a Google Cloud router: upgrade it with dormeto gcp routers install --project silent --region us-east1 --version 0.45.0",
		"✓ dmtr-can-europe-west1 0.44.0 → 0.45.0 in ", "2 upgraded",
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("stdout lacks %q", want)
		}
	}
}

func TestUpgradeDryRunWithVerdictsStartsNothing(t *testing.T) {
	api := &fakeAPI{routers: verdictUpgradeRouters}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "--all", "--dry-run", "--json")
	var got struct {
		Upgraded []any
		Skipped  []struct{ Router, Reason string }
	}
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil {
		t.Fatalf("%v: %q", err, r.stdout)
	}
	if r.exit != 0 || len(api.posted) != 0 || len(got.Upgraded) != 0 || len(got.Skipped) != 3 || got.Skipped[0].Reason != notGrantedText {
		t.Errorf("exit %d, posted %v, %+v", r.exit, api.posted, got)
	}
	if !strings.Contains(r.stderr, "dmtr-can-europe-west1  0.44.0 → 0.45.0") {
		t.Errorf("stderr %q", r.stderr)
	}
}

// A Google Cloud router named that the manager does not upgrade stops the command with the manager's sentence, before
// the plan and before any start, the routers named beside it included, and under --dry-run too.
func TestUpgradeOfANamedGoogleCloudRouterTheManagerRefusesStopsBeforeAnythingStarts(t *testing.T) {
	for _, args := range [][]string{
		{"routers", "upgrade", "dmtr-closed-europe-west1", "--yes"},
		{"routers", "upgrade", "r1", "dmtr-closed-europe-west1", "dmtr-can-europe-west1", "--yes"},
		{"routers", "upgrade", "dmtr-closed-europe-west1", "--dry-run"},
		{"routers", "upgrade", "dmtr-closed-europe-west1", "--yes", "--json"},
	} {
		api := &fakeAPI{routers: verdictUpgradeRouters}
		r := runFleet(t, api, "eu-west-1", args...)
		if r.exit != 1 || len(api.posted) != 0 || r.stdout != "" || r.stderr != "dmtr-closed-europe-west1: "+notGrantedText+"\n" {
			t.Errorf("%v: exit %d, posted %v, stdout %q, stderr %q", args, r.exit, api.posted, r.stdout, r.stderr)
		}
	}
}

// Named, a Google Cloud router up to date is skipped as an AWS one is, and one the manager can upgrade is upgraded.
func TestUpgradeOfNamedGoogleCloudRoutersUpToDateOrPossible(t *testing.T) {
	api := &fakeAPI{routers: verdictUpgradeRouters}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "dmtr-same-europe-west1", "--yes")
	if r.exit != 0 || len(api.posted) != 0 || !strings.Contains(r.stdout, "nothing to upgrade") || !strings.Contains(r.stdout, "up to date") {
		t.Errorf("up to date: exit %d, posted %v, stdout %q, stderr %q", r.exit, api.posted, r.stdout, r.stderr)
	}
	api = &fakeAPI{routers: verdictUpgradeRouters}
	r = runFleet(t, api, "eu-west-1", "routers", "upgrade", "dmtr-can-europe-west1", "--yes")
	if r.exit != 0 || len(api.posted) != 1 || api.posted[0] != `{"router":"dmtr-can-europe-west1","type":"upgrade-router"}` || !strings.Contains(r.stdout, "1 upgraded") {
		t.Errorf("possible: exit %d, posted %v, stdout %q, stderr %q", r.exit, api.posted, r.stdout, r.stderr)
	}
}

// The manager's refusal of a Google Cloud router's start is its verdict's 409, {error: conflict, message: <sentence>}, with
// no operation: the verdict changed since the routers were read. It is the upgrade's failure, printed as the sentence alone.
func TestUpgradeOfAGoogleCloudRouterRefusedAtTheStartFailsWithTheManagersSentence(t *testing.T) {
	body, _ := json.Marshal(map[string]string{"error": "conflict", "message": notGrantedText})
	api := &fakeAPI{routers: verdictUpgradeRouters, startAnswer: map[string]string{"dmtr-can-europe-west1": "409 " + string(body)}}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "dmtr-can-europe-west1", "--yes")
	want := "1 router to upgrade to 0.45.0\n  dmtr-can-europe-west1  0.44.0 → 0.45.0\n✗ dmtr-can-europe-west1: " + notGrantedText + "\n"
	if r.exit != 1 || r.stdout != want || r.stderr != "1 failed\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", r.exit, r.stdout, r.stderr)
	}
}

// A router that does not answer the manager's question before the operation exists: the manager's 502 router_error. Nothing
// was started, so it is a failure with the manager's message, not an upgrade that may run. The manager's 500 internal can
// follow the operation's creation: that one may have started.
func TestUpgradeStartTheRouterDidNotAnswerIsAFailureNotAStartThatMayRun(t *testing.T) {
	api := &fakeAPI{routers: verdictUpgradeRouters, startAnswer: map[string]string{"dmtr-can-europe-west1": `502 {"error":"router_error","message":"no answer within 20000 ms"}`}}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "dmtr-can-europe-west1", "--yes")
	if r.exit != 1 || !strings.HasSuffix(r.stdout, "✗ dmtr-can-europe-west1: no answer within 20000 ms\n") || r.stderr != "1 failed\n" {
		t.Errorf("router_error: exit %d, stdout %q, stderr %q", r.exit, r.stdout, r.stderr)
	}
	api = &fakeAPI{routers: verdictUpgradeRouters, startAnswer: map[string]string{"dmtr-can-europe-west1": `500 {"error":"internal","message":"internal error"}`}}
	r = runFleet(t, api, "eu-west-1", "routers", "upgrade", "dmtr-can-europe-west1", "--yes")
	if r.exit != 1 || !strings.Contains(r.stdout, "✗ dmtr-can-europe-west1: the manager may have started it, check its Operations view (internal error)") || !strings.Contains(r.stderr, "1 unknown") {
		t.Errorf("internal: exit %d, stdout %q, stderr %q", r.exit, r.stdout, r.stderr)
	}
}

// A row whose cloud this CLI does not know (neither aws, gcp nor absent) is never upgraded: skipped, with its cloud. An AWS
// row carrying a verdict is planned from its version alone.
func TestUpgradeSkipsARouterOfAnUnknownCloudAndIgnoresAnAWSRowsVerdict(t *testing.T) {
	api := &fakeAPI{routers: oddUpgradeRouters}
	r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "--all", "--yes", "--concurrency", "1")
	t.Logf("\n%s", r.stdout)
	if r.exit != 0 || len(api.posted) != 2 || api.posted[0] != `{"router":"prod-eu","type":"upgrade-router"}` || api.posted[1] != `{"router":"dmtr-can-europe-west1","type":"upgrade-router"}` {
		t.Fatalf("exit %d, posted %v, stderr %q", r.exit, api.posted, r.stderr)
	}
	flat := strings.Join(strings.Fields(r.stdout), " ")
	for _, want := range []string{`dmtr-odd-europe-west1 its cloud is one this CLI does not know ("GCP")`, "forged up to date", "prod-eu 0.44.0 → 0.45.0"} {
		if !strings.Contains(flat, want) {
			t.Errorf("stdout lacks %q", want)
		}
	}
	api = &fakeAPI{routers: oddUpgradeRouters}
	r = runFleet(t, api, "eu-west-1", "routers", "upgrade", "dmtr-odd-europe-west1", "forged", "--yes")
	if r.exit != 0 || len(api.posted) != 0 || !strings.Contains(r.stdout, "nothing to upgrade") {
		t.Errorf("named: exit %d, posted %v, stdout %q, stderr %q", r.exit, api.posted, r.stdout, r.stderr)
	}
}

// A fleet with what `dormeto gcp routers upgrade` must not reach: an AWS router to upgrade that serves the tag team=payments
// (prod-eu), an AWS row up to date that carries a forged verdict, and a row whose cloud is in another casing.
const oddUpgradeRouters = `{"routers":[
 {"name":"prod-eu","cloud":"aws","region":"eu-west-1","account":"1","source":"manager","version":"0.44.0"},
 {"name":"forged","cloud":"aws","region":"eu-west-1","account":"1","source":"manager","version":"0.45.0","upgrade":{"possible":true,"to":"9.9.9"}},
 {"name":"dmtr-odd-europe-west1","cloud":"GCP","region":"europe-west1","account":"odd","source":"cli","version":"0.44.0","upgrade":{"possible":true,"to":"0.45.0"}},
 {"name":"dmtr-can-europe-west1","cloud":"gcp","region":"europe-west1","account":"can","source":"cli","version":"0.44.0","upgrade":{"possible":true,"to":"0.45.0"}}
],"available":{"version":"0.45.0"}}`

// The AWS routers of --all are planned and started as they were before the verdicts, whatever the Google Cloud rows say.
func TestUpgradeAllStartsTheSameAWSRoutersWithOrWithoutVerdicts(t *testing.T) {
	const aws = `{"name":"r1","cloud":"aws","region":"eu-west-1","account":"1","source":"manager","version":"0.44.0"},
 {"name":"r2","region":"eu-west-1","account":"1","source":"manager","version":"0.45.0"},
 {"name":"tf","region":"eu-west-1","source":"terraform","version":"0.20.0"},
 {"name":"r3","cloud":"aws","region":"eu-west-3","account":"2","source":"manager","version":"0.43.0"}`
	started := func(rows string) (posted []string, lines []string) {
		api := &fakeAPI{routers: `{"routers":[` + rows + `],"available":{"version":"0.45.0"}}`}
		r := runFleet(t, api, "eu-west-1", "routers", "upgrade", "--all", "--yes", "--concurrency", "1")
		if r.exit != 0 {
			t.Fatalf("exit %d, stderr %q", r.exit, r.stderr)
		}
		for _, l := range strings.Split(r.stdout, "\n") {
			if f := strings.Fields(l); len(f) > 0 && (f[0] == "r1" || f[0] == "r2" || f[0] == "r3" || f[0] == "tf") {
				lines = append(lines, strings.Join(f, " "))
			}
		}
		return api.posted, lines
	}
	alonePosted, aloneLines := started(aws)
	want := []string{`{"router":"r1","type":"upgrade-router"}`, `{"router":"r3","type":"upgrade-router"}`}
	if fmt.Sprint(alonePosted) != fmt.Sprint(want) {
		t.Fatalf("posted %v", alonePosted)
	}
	mixedPosted, mixedLines := started(aws + `,
 {"name":"dmtr-closed-europe-west1","cloud":"gcp","region":"europe-west1","account":"closed","source":"cli","version":"0.44.0","upgrade":{"possible":false,"reason":"own-image","text":"own"}},
 {"name":"dmtr-silent-us-east1","cloud":"gcp","region":"us-east1","account":"silent","source":"cli","version":"0.44.0"}`)
	if fmt.Sprint(mixedPosted) != fmt.Sprint(want) || fmt.Sprint(mixedLines) != fmt.Sprint(aloneLines) {
		t.Errorf("posted %v, lines %v, alone %v", mixedPosted, mixedLines, aloneLines)
	}
}
