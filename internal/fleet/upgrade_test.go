package fleet

// The plan of an upgrade and its run against a fake Operations, with injected time: the skip reasons, how many run at
// once, the failures and a context cancelled while following.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/aws"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPlanUpgradeSkipReasons(t *testing.T) {
	rs := []Router{
		{Name: "old", Version: "0.29.0"},
		{Name: "dev", Version: "0.30.0-dev.1"},
		{Name: "tf", Source: "terraform", Version: "0.28.0"},
		{Name: "same", Version: "0.30.0"},
		{Name: "ahead", Version: "0.31.0-dev.1"},
		{Name: "lost", Error: "timed out"},
		{Name: "blind"},
		{Name: "busy", Version: "0.29.0", Operation: &OpRef{ID: "op-9", Type: "upgrade-router"}},
	}
	p := PlanUpgrade(rs, "0.30.0")
	var up []string
	for _, s := range p.Upgrade {
		up = append(up, fmt.Sprintf("%s %s>%s", s.Router, s.From, s.To))
	}
	if got := strings.Join(up, ","); got != "old 0.29.0>0.30.0,dev 0.30.0-dev.1>0.30.0" {
		t.Errorf("upgraded %s", got)
	}
	want := map[string]string{
		"tf":    "written in Terraform (upgraded with its Terraform)",
		"same":  "up to date",
		"ahead": "newer than the version available",
		"lost":  "its version is unknown (timed out)",
		"blind": "its version is unknown",
		"busy":  "an operation running on it (upgrade-router op-9)",
	}
	if len(p.Skipped) != len(want) {
		t.Fatalf("skipped %+v", p.Skipped)
	}
	for _, s := range p.Skipped {
		if want[s.Router] != s.Reason {
			t.Errorf("%s: %q, want %q", s.Router, s.Reason, want[s.Router])
		}
	}
}

// A Google Cloud router is skipped as an AWS one is when it is up to date, newer or of unknown version; below the version
// available, it is skipped with the install that upgrades it, at that version, as the manager and the dashboard say it.
func TestPlanUpgradeOfGoogleCloudRouters(t *testing.T) {
	gcp := func(name, version string) Router {
		return Router{Name: name, Cloud: "gcp", Account: "dormeto-dev", Region: "europe-west2", Source: "cli", Version: version}
	}
	lost := gcp("lost", "")
	lost.Error = "timed out"
	p := PlanUpgrade([]Router{gcp("old", "0.39.0"), gcp("same", "0.40.0"), gcp("ahead", "0.41.0-dev.1"), gcp("blind", ""), lost}, "0.40.0")
	want := map[string]string{
		"old":   "a Google Cloud router: upgrade it with dormeto gcp routers install --project dormeto-dev --region europe-west2 --version 0.40.0",
		"same":  "up to date",
		"ahead": "newer than the version available",
		"blind": "its version is unknown",
		"lost":  "its version is unknown (timed out)",
	}
	if len(p.Upgrade) != 0 || len(p.Skipped) != len(want) {
		t.Fatalf("plan %+v", p)
	}
	for _, s := range p.Skipped {
		if want[s.Router] != s.Reason {
			t.Errorf("%s: %q, want %q", s.Router, s.Reason, want[s.Router])
		}
	}
}

func TestPlanText(t *testing.T) {
	p := PlanUpgrade([]Router{{Name: "old", Version: "0.29.0"}, {Name: "same", Version: "0.30.0"}}, "0.30.0")
	got := p.Text()
	t.Logf("\n%s", got)
	for _, w := range []string{"1 router to upgrade to 0.30.0", "old", "0.29.0 → 0.30.0", "1 skipped", "same", "up to date"} {
		if !strings.Contains(got, w) {
			t.Errorf("lacks %q in %q", w, got)
		}
	}
	if !strings.Contains(PlanUpgrade(nil, "0.30.0").Text(), "nothing to upgrade") {
		t.Error("empty plan")
	}
}

// fakeOps is an Operations whose operations end after `polls` follow-ups. It counts those running at once.
type fakeOps struct {
	mu          sync.Mutex
	polls       int
	started     []string
	seen        map[string]int
	running     int
	peak        int
	failWith    map[string]Operation // router -> the final operation it ends with
	refuse      map[string]error
	getErr      error
	getErrOnce  error // the error of the first getErrOnceN reads
	getErrOnceN int
	startFn     func(context.Context) error // called by Start, its error refuses the start
	gets        int
	getErrs     int           // the first reads that fail with a transient error
	barrier     int           // Get waits until this many routers have started
	ready       chan struct{} // closed at the barrier
	onStart     func(n int)   // called with the number started, after a start
	onGet       func()
}

func (f *fakeOps) Start(ctx context.Context, router string) (Operation, error) {
	if err := ctx.Err(); err != nil {
		return Operation{}, err
	}
	if f.startFn != nil {
		if err := f.startFn(ctx); err != nil {
			return Operation{}, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.refuse[router]; err != nil {
		return Operation{}, err
	}
	f.started = append(f.started, router)
	if f.seen == nil {
		f.seen = map[string]int{}
	}
	f.running++
	f.peak = max(f.peak, f.running)
	if f.barrier > 0 && len(f.started) == f.barrier {
		close(f.ready)
	}
	if f.onStart != nil {
		f.onStart(len(f.started))
	}
	return Operation{ID: "op-" + router, Status: "running"}, nil
}

func (f *fakeOps) Get(ctx context.Context, id string) (Operation, error) {
	if f.onGet != nil {
		f.onGet()
	}
	if f.ready != nil {
		select {
		case <-f.ready:
		case <-ctx.Done():
			return Operation{}, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	if f.getErrOnceN > 0 {
		f.getErrOnceN--
		return Operation{}, f.getErrOnce
	}
	if f.getErrs > 0 {
		f.getErrs--
		return Operation{}, &url.Error{Op: "Get", URL: "https://x", Err: errors.New("connection reset")}
	}
	if f.getErr != nil {
		return Operation{}, f.getErr
	}
	f.seen[id]++
	if f.seen[id] < f.polls {
		return Operation{ID: id, Status: "running"}, nil
	}
	f.running--
	if op, ok := f.failWith[strings.TrimPrefix(id, "op-")]; ok {
		op.ID = id
		return op, nil
	}
	return Operation{ID: id, Status: "succeeded"}, nil
}

// clock is a fake time: Sleep advances it.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
	return nil
}

func options(c *clock, n int, events *[]Event) UpgradeOptions {
	var mu sync.Mutex
	return UpgradeOptions{Concurrency: n, Poll: 5 * time.Second, Sleep: c.sleep, Now: c.now,
		Progress: func(e Event) { mu.Lock(); *events = append(*events, e); mu.Unlock() }}
}

func planOf(names ...string) Plan {
	p := Plan{Available: "0.30.0"}
	for _, n := range names {
		p.Upgrade = append(p.Upgrade, Step{Router: n, From: "0.29.0", To: "0.30.0"})
	}
	return p
}

func TestUpgradeNeverRunsMoreThanConcurrency(t *testing.T) {
	ops := &fakeOps{polls: 3, barrier: 2, ready: make(chan struct{})} // none ends before two have started
	var ev []Event
	c := &clock{t: time.Unix(0, 0)}
	res := Upgrade(t.Context(), ops, planOf("a", "b", "c", "d", "e"), options(c, 2, &ev))
	if ops.peak != 2 || len(ops.started) != 5 {
		t.Errorf("peak %d, started %v", ops.peak, ops.started)
	}
	if res.Failed() != 0 || len(res.Upgraded) != 5 || res.Stopped {
		t.Fatalf("%+v", res)
	}
	for _, o := range res.Upgraded {
		if o.Status != "succeeded" || o.Operation != "op-"+o.Router || o.From != "0.29.0" || o.To != "0.30.0" {
			t.Errorf("%+v", o)
		}
	}
	lines := res.Upgraded[0].Line()
	if !strings.HasPrefix(lines, "✓ a 0.29.0 → 0.30.0 in ") || !strings.Contains(lines, "(operation op-a)") {
		t.Errorf("line %q", lines)
	}
	t.Logf("%s", lines)
}

func TestUpgradeFailedKeepsTheStepAndDetail(t *testing.T) {
	ops := &fakeOps{polls: 1, failWith: map[string]Operation{"b": {Status: "failed", Steps: []OperationStep{
		{Name: "backup", Status: "done"}, {Name: "update-stack", Status: "failed", Detail: "role missing"}}}}}
	var ev []Event
	res := Upgrade(t.Context(), ops, planOf("a", "b"), options(&clock{}, 4, &ev))
	if res.Failed() != 1 {
		t.Fatalf("%+v", res)
	}
	b := res.Upgraded[1]
	if b.Status != "failed" || b.Error != "update-stack: role missing" {
		t.Errorf("%+v", b)
	}
	if got := b.Line(); got != "✗ b: update-stack: role missing (operation op-b)" {
		t.Errorf("line %q", got)
	}
	ended := 0
	for _, e := range ev {
		if e.Ended {
			ended++
		}
	}
	if ended != 2 {
		t.Errorf("events %+v", ev)
	}
}

func TestUpgradeRefusedStartIsFailedWithItsMessage(t *testing.T) {
	ops := &fakeOps{polls: 1, refuse: map[string]error{"a": &APIError{Status: 409, Code: "conflict", Message: "an operation runs on router a"}}}
	res := Upgrade(t.Context(), ops, planOf("a", "b"), options(&clock{}, 4, new([]Event)))
	a := res.Upgraded[0]
	if a.Status != "failed" || a.Error != "an operation runs on router a" || a.Operation != "" || res.Failed() != 1 {
		t.Errorf("%+v", res)
	}
	if got := a.Line(); got != "✗ a: an operation runs on router a" {
		t.Errorf("line %q", got)
	}
	if res.Upgraded[1].Status != "succeeded" {
		t.Errorf("b: %+v", res.Upgraded[1])
	}
}

func TestUpgradeCancelledWhileFollowingReportsStartedAsRunning(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	ops := &fakeOps{polls: 100, barrier: 2, ready: make(chan struct{})}
	ops.onStart = func(n int) { // at the second start
		if n == 2 {
			cancel()
		}
	}
	res := Upgrade(ctx, ops, planOf("a", "b", "c"), options(&clock{}, 2, new([]Event)))
	if !res.Stopped {
		t.Fatal("not stopped")
	}
	got := map[string]string{}
	for _, o := range res.Upgraded {
		got[o.Router] = o.Status
	}
	if got["a"] != "running" || got["b"] != "running" || got["c"] != "not started" {
		t.Errorf("%v", got)
	}
	if res.Failed() != 0 || res.Running() != 2 || res.NotStarted() != 1 || res.Unfinished() != 2 {
		t.Errorf("failed %d, running %d, not started %d, unfinished %d", res.Failed(), res.Running(), res.NotStarted(), res.Unfinished())
	}
	if len(ops.started) != 2 {
		t.Errorf("started %v", ops.started)
	}
}

// A goroutine that got its slot just before the cancellation starts nothing, and that is no failure.
func TestFollowOnADoneContextStartsNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ops := &fakeOps{polls: 1}
	o := follow(ctx, ops, Step{"a", "0.29.0", "0.30.0"}, options(&clock{}, 1, new([]Event)), func(Event) {})
	if o.Status != "not started" || o.Error != "" || len(ops.started) != 0 {
		t.Errorf("%+v, started %v", o, ops.started)
	}
}

func TestUpgradeFollowingSurvivesTransientErrors(t *testing.T) {
	ops := &fakeOps{polls: 1, getErrs: 10}
	res := Upgrade(t.Context(), ops, planOf("a"), options(&clock{}, 1, new([]Event)))
	if res.Upgraded[0].Status != "succeeded" || res.Failed() != 0 {
		t.Errorf("%+v", res.Upgraded[0])
	}
}

func TestUpgradeFollowingTransientErrorsEndWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	ops := &fakeOps{polls: 1, getErrs: 1 << 30}
	ops.onGet = func() {
		ops.mu.Lock()
		n := ops.getErrs
		ops.mu.Unlock()
		if n < 1<<30-20 {
			cancel()
		}
	}
	res := Upgrade(ctx, ops, planOf("a"), options(&clock{}, 1, new([]Event)))
	if res.Upgraded[0].Status != "running" || res.Unfinished() != 1 || !res.Stopped {
		t.Errorf("%+v", res)
	}
}

func TestUpgradeLosingTheOperationIsNotASuccess(t *testing.T) {
	ops := &fakeOps{polls: 1, getErr: &APIError{Status: 403, Message: "boom"}} // a refusal will not pass
	res := Upgrade(t.Context(), ops, planOf("a"), options(&clock{}, 1, new([]Event)))
	o := res.Upgraded[0]
	if o.Status != "unknown" || !strings.Contains(o.Error, "boom") || res.Failed() != 1 || res.Unfinished() != 1 {
		t.Errorf("%+v", o)
	}
	if got := res.Summary(); got != "1 unknown" {
		t.Errorf("summary %q", got)
	}
}

func TestUpgradeStartFailingWith5xxOrTransportErrorMayHaveStarted(t *testing.T) {
	for name, err := range map[string]error{
		"5xx":       &APIError{Status: 502, Message: "bad gateway"},
		"transport": &url.Error{Op: "Post", URL: "https://x", Err: errors.New("i/o timeout")},
	} {
		t.Run(name, func(t *testing.T) {
			ops := &fakeOps{polls: 1, refuse: map[string]error{"a": err}}
			res := Upgrade(t.Context(), ops, planOf("a"), options(&clock{}, 1, new([]Event)))
			a := res.Upgraded[0]
			if a.Status != "unknown" || !strings.Contains(a.Error, "the manager may have started it, check its Operations view (") ||
				!strings.Contains(a.Error, err.Error()) || res.Failed() != 1 {
				t.Errorf("%+v", a)
			}
		})
	}
}

// The manager's router_error is its answer when a router did not answer its question, asked before the operation is
// created: nothing started. Any other 5xx of the manager may follow the creation.
func TestUpgradeStartFailingWithTheManagersRouterErrorDidNotStart(t *testing.T) {
	ops := &fakeOps{polls: 1, refuse: map[string]error{"a": &APIError{Status: 502, Code: "router_error", Message: "no answer within 20000 ms"}}}
	res := Upgrade(t.Context(), ops, planOf("a"), options(&clock{}, 1, new([]Event)))
	if a := res.Upgraded[0]; a.Status != "failed" || a.Error != "no answer within 20000 ms" || res.Unfinished() != 0 {
		t.Errorf("%+v", a)
	}
	ops = &fakeOps{polls: 1, refuse: map[string]error{"a": &APIError{Status: 500, Code: "internal", Message: "internal error"}}}
	res = Upgrade(t.Context(), ops, planOf("a"), options(&clock{}, 1, new([]Event)))
	if a := res.Upgraded[0]; a.Status != "unknown" || !strings.Contains(a.Error, "the manager may have started it") {
		t.Errorf("%+v", a)
	}
}

// A router whose cloud is neither absent, aws nor gcp is never upgraded, whatever its version or its verdict says; an
// absent cloud is AWS's (a manager before Google Cloud).
func TestPlanUpgradeSkipsARouterOfAnUnknownCloud(t *testing.T) {
	p := PlanUpgrade([]Router{
		{Name: "odd", Cloud: "GCP", Version: "0.29.0", Upgrade: &RouterUpgrade{Possible: true, To: "0.30.0"}},
		{Name: "azure", Cloud: "azure", Version: "0.29.0"},
		{Name: "bare", Version: "0.29.0"}, {Name: "aws", Cloud: "aws", Version: "0.29.0"},
	}, "0.30.0")
	if len(p.Upgrade) != 2 || p.Upgrade[0].Router != "bare" || p.Upgrade[1].Router != "aws" || len(p.Skipped) != 2 ||
		p.Skipped[0] != (Skip{"odd", `its cloud is one this CLI does not know ("GCP")`}) || p.Skipped[1] != (Skip{"azure", `its cloud is one this CLI does not know ("azure")`}) {
		t.Errorf("%+v", p)
	}
}

func TestUpgradeStartRefusedWith4xxDidNotStart(t *testing.T) {
	for _, status := range []int{403, 404, 409} {
		ops := &fakeOps{polls: 1, refuse: map[string]error{"a": &APIError{Status: status, Message: "no"}}}
		a := Upgrade(t.Context(), ops, planOf("a"), options(&clock{}, 1, new([]Event)))
		if o := a.Upgraded[0]; o.Status != "failed" || o.Error != "no" {
			t.Errorf("%d: %+v", status, o)
		}
	}
}

func TestUpgradeCutShortStartUsesTheSameWording(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	ops := &fakeOps{polls: 1, startFn: func(context.Context) error { cancel(); return context.Canceled }}
	res := Upgrade(ctx, ops, planOf("a"), options(&clock{}, 1, new([]Event)))
	want := "interrupted while starting: the manager may have started it, check its Operations view (context canceled)"
	if o := res.Upgraded[0]; o.Status != "unknown" || o.Error != want {
		t.Errorf("%+v", o)
	}
}

func TestUpgradeFollowingGivesUpOnANonAPIError(t *testing.T) {
	for _, err := range []error{
		errors.New("AWS credentials: the SSO session has expired"),
		errors.New("decode the manager's answer: invalid character"),
		&APIError{Status: 404, Message: "no such operation"},
	} {
		ops := &fakeOps{polls: 1, getErr: err}
		res := Upgrade(t.Context(), ops, planOf("a"), options(&clock{}, 1, new([]Event)))
		o := res.Upgraded[0]
		if o.Status != "unknown" || !strings.Contains(o.Error, err.Error()) {
			t.Errorf("%v: %+v", err, o)
		}
		if ops.gets != refusedAfter {
			t.Errorf("%v: %d reads, want %d", err, ops.gets, refusedAfter)
		}
	}
}

func TestUpgradeFollowingWaitsOutNetworkErrors429And5xx(t *testing.T) {
	for _, err := range []error{
		&url.Error{Op: "Get", URL: "https://x", Err: errors.New("reset")},
		&APIError{Status: 429}, &APIError{Status: 503},
	} {
		ops := &fakeOps{polls: 1, getErrOnce: err, getErrOnceN: 10}
		res := Upgrade(t.Context(), ops, planOf("a"), options(&clock{}, 1, new([]Event)))
		if res.Upgraded[0].Status != "succeeded" {
			t.Errorf("%v: %+v", err, res.Upgraded[0])
		}
	}
}

func TestUpgradeStartNotSentIsFailedNotStarted(t *testing.T) {
	// the credentials may fail with a network error (an SSO token fetch): still nothing was sent
	err := &notSentError{fmt.Errorf("AWS credentials: %w", &url.Error{Op: "Post", URL: "https://sso", Err: errors.New("i/o timeout")})}
	ops := &fakeOps{polls: 1, refuse: map[string]error{"a": err}}
	res := Upgrade(t.Context(), ops, planOf("a"), options(&clock{}, 1, new([]Event)))
	if o := res.Upgraded[0]; o.Status != "failed" || !strings.Contains(o.Error, "not started") || strings.Contains(o.Error, "may have started") {
		t.Errorf("%+v", o)
	}
}

func TestUpgradeStartAnsweredButUnreadableIsUnknown(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "<html>") })
	res := Upgrade(t.Context(), NewOperations(c), planOf("a"), options(&clock{}, 1, new([]Event)))
	o := res.Upgraded[0]
	if o.Status != "unknown" || o.Operation != "" || !strings.Contains(o.Error, "the manager may have started it, check its Operations view (") || res.Failed() != 1 {
		t.Errorf("%+v", o)
	}
}

func TestUpgradeNotSentBeatsInterrupted(t *testing.T) {
	// cancelled (--timeout, a signal): reported like the starts the stop pre-empted
	ctx, cancel := context.WithCancel(t.Context())
	err := &notSentError{errors.New("AWS credentials: expired")}
	ops := &fakeOps{polls: 1, startFn: func(context.Context) error { cancel(); return err }}
	res := Upgrade(ctx, ops, planOf("a"), options(&clock{}, 1, new([]Event)))
	if o := res.Upgraded[0]; o.Status != "not started" || strings.Contains(o.Error, "interrupted") || o.Operation != "" {
		t.Errorf("%+v", o)
	}
	if !res.Stopped {
		t.Errorf("%+v", res)
	}
}

func TestUpgradeNotSentUncancelledIsFailed(t *testing.T) {
	err := &notSentError{errors.New("AWS credentials: expired")}
	ops := &fakeOps{polls: 1, startFn: func(context.Context) error { return err }}
	res := Upgrade(t.Context(), ops, planOf("a"), options(&clock{}, 1, new([]Event)))
	if o := res.Upgraded[0]; o.Status != "failed" || o.Error != "not started: AWS credentials: expired" || res.Stopped {
		t.Errorf("%+v", o)
	}
}

func TestUpgradeStartWithoutOperationIDIsUnknown(t *testing.T) {
	for name, body := range map[string]string{"empty body": "", "no id": `{"status":"running"}`} {
		t.Run(name, func(t *testing.T) {
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
			ev := new([]Event)
			res := Upgrade(t.Context(), NewOperations(c), planOf("a"), options(&clock{}, 1, ev))
			o := res.Upgraded[0]
			if o.Status != "unknown" || o.Operation != "" || !strings.Contains(o.Error, "the manager may have started it") || res.Failed() != 1 {
				t.Errorf("%+v", o)
			}
		})
	}
}

type failingCreds struct{}

func (failingCreds) Retrieve(context.Context) (aws.Credentials, error) {
	return aws.Credentials{}, errors.New("expired")
}

func TestUpgradeRealClientCredentialsFailureReadsNotStarted(t *testing.T) {
	c := newTestClient(t, func(http.ResponseWriter, *http.Request) { t.Error("nothing is sent") })
	c.creds = failingCreds{}
	res := Upgrade(t.Context(), NewOperations(c), planOf("a"), options(&clock{}, 1, new([]Event)))
	if o := res.Upgraded[0]; o.Status != "failed" || o.Error != "not started: AWS credentials: expired" {
		t.Errorf("%+v", o)
	}
}

// A Google Cloud router with the manager's verdict is planned from it alone: upgraded when possible (to the verdict's
// version, whatever the versions compare to), skipped as up to date, or skipped with the manager's sentence. A router
// busy with an operation is skipped as an AWS one is; one without a verdict keeps the install command.
func TestPlanUpgradeReadsAGoogleCloudRoutersVerdict(t *testing.T) {
	gcp := func(name, version string, u *RouterUpgrade) Router {
		return Router{Name: name, Cloud: "gcp", Account: "my-project", Region: "europe-west1", Source: "cli", Version: version, Upgrade: u}
	}
	notGranted := "This router's project has not allowed upgrades from the manager: dormeto gcp routers install --project my-project --region europe-west1 --version 0.45.0 --with upgrades"
	busy := gcp("busy", "0.44.0", &RouterUpgrade{Possible: true, To: "0.45.0"})
	busy.Operation = &OpRef{ID: "op-9", Type: "upgrade-router"}
	p := PlanUpgrade([]Router{
		gcp("can", "0.44.0", &RouterUpgrade{Possible: true, To: "0.45.0"}),
		gcp("said", "0.45.0", &RouterUpgrade{Possible: true, To: "0.45.1"}), // the manager's word, not the CLI's comparison
		gcp("same", "0.45.0", &RouterUpgrade{Reason: "up-to-date"}),
		gcp("closed", "0.44.0", &RouterUpgrade{Reason: "upgrade-not-granted", Text: notGranted}),
		gcp("mute", "0.44.0", &RouterUpgrade{Reason: "some-new-reason"}),
		busy,
		gcp("silent", "0.44.0", nil),
	}, "0.45.0")
	var up []string
	for _, s := range p.Upgrade {
		up = append(up, fmt.Sprintf("%s %s>%s", s.Router, s.From, s.To))
	}
	if got := strings.Join(up, ","); got != "can 0.44.0>0.45.0,said 0.45.0>0.45.1" {
		t.Errorf("upgraded %s", got)
	}
	want := map[string]string{
		"same":   "up to date",
		"closed": notGranted,
		"mute":   "the manager does not upgrade it (some-new-reason)",
		"busy":   "an operation running on it (upgrade-router op-9)",
		"silent": "a Google Cloud router: upgrade it with dormeto gcp routers install --project my-project --region europe-west1 --version 0.45.0",
	}
	if len(p.Skipped) != len(want) {
		t.Fatalf("skipped %+v", p.Skipped)
	}
	for _, s := range p.Skipped {
		if want[s.Router] != s.Reason {
			t.Errorf("%s: %q, want %q", s.Router, s.Reason, want[s.Router])
		}
	}
}

// An `upgrade` on a router that is not Google Cloud's is not read: an AWS router's plan is the versions' alone.
func TestPlanUpgradeOfAnAWSRouterIgnoresAVerdict(t *testing.T) {
	no := &RouterUpgrade{Reason: "upgrade-not-granted", Text: "no"}
	yes := &RouterUpgrade{Possible: true, To: "9.9.9"}
	rows := []Router{
		{Name: "old", Cloud: "aws", Version: "0.29.0", Upgrade: no}, {Name: "bare", Version: "0.29.0", Upgrade: no},
		{Name: "same", Cloud: "aws", Version: "0.30.0", Upgrade: yes}, {Name: "tf", Source: "terraform", Version: "0.28.0", Upgrade: yes},
	}
	with := PlanUpgrade(rows, "0.30.0")
	without := PlanUpgrade([]Router{
		{Name: "old", Cloud: "aws", Version: "0.29.0"}, {Name: "bare", Version: "0.29.0"},
		{Name: "same", Cloud: "aws", Version: "0.30.0"}, {Name: "tf", Source: "terraform", Version: "0.28.0"},
	}, "0.30.0")
	if with.Text() != without.Text() || len(with.Upgrade) != 2 || with.Upgrade[0].To != "0.30.0" || len(Refusals(rows, []string{"old", "bare", "same", "tf"})) != 0 {
		t.Errorf("with a verdict:\n%s\nwithout:\n%s", with.Text(), without.Text())
	}
}

// Refusals are the named Google Cloud routers the manager says it does not upgrade, with its sentence: not one up to
// date, busy, without a verdict or not named, and never an AWS router.
func TestRefusalsAreTheNamedGoogleCloudRoutersTheManagerDoesNotUpgrade(t *testing.T) {
	gcp := func(name string, u *RouterUpgrade) Router {
		return Router{Name: name, Cloud: "gcp", Account: "my-project", Region: "europe-west1", Source: "cli", Version: "0.44.0", Upgrade: u}
	}
	busy := gcp("busy", &RouterUpgrade{Reason: "own-image", Text: "own"})
	busy.Operation = &OpRef{ID: "op-9", Type: "upgrade-router"}
	rs := []Router{
		gcp("closed", &RouterUpgrade{Reason: "upgrade-not-granted", Text: "not granted: run the install"}),
		gcp("unnamed", &RouterUpgrade{Reason: "own-image", Text: "own"}),
		gcp("same", &RouterUpgrade{Reason: "up-to-date"}),
		gcp("can", &RouterUpgrade{Possible: true, To: "0.45.0"}),
		gcp("silent", nil),
		busy,
		{Name: "aws", Cloud: "aws", Version: "0.44.0", Upgrade: &RouterUpgrade{Reason: "own-image", Text: "own"}},
	}
	got := Refusals(rs, []string{"closed", "same", "can", "silent", "busy", "aws"})
	if len(got) != 1 || got[0] != (Skip{"closed", "not granted: run the install"}) {
		t.Errorf("refusals %+v", got)
	}
}

// The manager's verdict is read from a router's row, and the row is passed through as it was sent.
func TestRouterDecodesTheUpgradeVerdict(t *testing.T) {
	row := `{"name":"dmtr-p-europe-west1","cloud":"gcp","upgrade":{"possible":false,"reason":"own-image","text":"own","last":{"state":"done"}}}`
	var r Router
	if err := json.Unmarshal([]byte(row), &r); err != nil {
		t.Fatal(err)
	}
	if r.Upgrade == nil || r.Upgrade.Possible || r.Upgrade.Reason != "own-image" || r.Upgrade.Text != "own" {
		t.Errorf("%+v", r.Upgrade)
	}
	if b, _ := json.Marshal(r); string(b) != row {
		t.Errorf("passed through as %s", b)
	}
	var bare Router
	if err := json.Unmarshal([]byte(`{"name":"r1"}`), &bare); err != nil || bare.Upgrade != nil {
		t.Errorf("%v %+v", err, bare.Upgrade)
	}
}
