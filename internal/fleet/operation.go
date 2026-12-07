package fleet

// The manager's operations: their records, and how one is started, read and followed until it ends. Router installs,
// upgrades and uninstalls, onboarding, offboarding, exclusions and the manager's update all run as operations.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Operation is a record of the manager's operations: what the CLI reads of it. The record as the API sent it is kept, so
// --json prints every field (input, context, holds), not only these.
type Operation struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	Status     string          `json:"status"` // running, succeeded or failed
	Target     OperationTarget `json:"target"`
	Steps      []OperationStep `json:"steps"`
	Error      string          `json:"error,omitempty"`
	By         string          `json:"by,omitempty"`
	CreatedAt  string          `json:"createdAt,omitempty"`
	UpdatedAt  string          `json:"updatedAt,omitempty"`
	FinishedAt string          `json:"finishedAt,omitempty"`

	raw json.RawMessage
}

// OperationTarget is what an operation acts on, as the manager records it: an account and region (a router's install,
// upgrade or uninstall; the manager's update, with its version), a workload (offboard: its router and id too), a
// candidate's target group and load balancer (onboard), an exclusion (exclude, lift-exclusion), an account alone (its
// connection).
type OperationTarget struct {
	Account         string `json:"account,omitempty"`
	Region          string `json:"region,omitempty"`
	Router          string `json:"router,omitempty"`
	WorkloadID      string `json:"workloadId,omitempty"`
	TargetGroupARN  string `json:"targetGroupArn,omitempty"`
	LoadBalancerARN string `json:"loadBalancerArn,omitempty"`
	ExclusionID     string `json:"exclusionId,omitempty"`
	Version         string `json:"version,omitempty"`
	// The cloud of its account, "gcp" for a Google Cloud project's (a manager before Google Cloud names none).
	Cloud string `json:"cloud,omitempty"`
}

// OperationStep is one step of an operation: pending, running, done, skipped or failed.
type OperationStep struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Detail     string `json:"detail,omitempty"`
	StartedAt  string `json:"startedAt,omitempty"`
	FinishedAt string `json:"finishedAt,omitempty"`
}

type operationFields Operation // without the methods below, so that decoding does not recurse

func (o *Operation) UnmarshalJSON(data []byte) error {
	var f operationFields
	if err := json.Unmarshal(data, &f); err != nil {
		return err
	}
	*o = Operation(f)
	o.raw = append(json.RawMessage(nil), data...)
	return nil
}

// MarshalJSON is the record as the API sent it, or the fields known when it was built here.
func (o Operation) MarshalJSON() ([]byte, error) {
	if o.raw != nil {
		return o.raw, nil
	}
	return json.Marshal(operationFields(o))
}

// Current is the step the operation is at: the running one, else the failed one, else the last one done; nil when no
// step has begun.
func (o Operation) Current() *OperationStep {
	var failed, done *OperationStep
	for i := range o.Steps {
		switch o.Steps[i].Status {
		case "running":
			return &o.Steps[i]
		case "failed":
			if failed == nil {
				failed = &o.Steps[i]
			}
		case "done":
			done = &o.Steps[i]
		}
	}
	if failed != nil {
		return failed
	}
	return done
}

// TargetText is the target as the CLI names it: <router>/<workload>, the router, the candidate's target group name,
// <account>/<region>, the exclusion, or the account.
func (o Operation) TargetText() string {
	t := o.Target
	switch {
	case t.Router != "" && t.WorkloadID != "":
		return t.Router + "/" + t.WorkloadID
	case t.Router != "":
		return t.Router
	case t.TargetGroupARN != "":
		return TargetGroupName(t.TargetGroupARN)
	case t.ExclusionID != "":
		return "exclusion " + t.ExclusionID
	case t.Account != "" && t.Region != "":
		return t.Account + "/" + t.Region
	}
	return t.Account
}

// Workload is the workload an onboarding or an offboarding concerns, once known: the operation's target (what a member
// is shown), else its context (an onboarding's preview names it). The router is "" when the record does not name it.
func (o Operation) Workload() (router, id string) {
	router, id = o.Target.Router, o.Target.WorkloadID
	var ctx struct {
		Context struct {
			WorkloadID string `json:"workloadId"`
			Router     struct {
				Name string `json:"name"`
			} `json:"router"`
		} `json:"context"`
	}
	if json.Unmarshal(o.raw, &ctx) == nil {
		router, id = orStr(router, ctx.Context.Router.Name), orStr(id, ctx.Context.WorkloadID)
	}
	return router, id
}

// StartOperation starts an operation: POST /operations with body ({type, …}), the record it answers.
func StartOperation(ctx context.Context, c *Client, body map[string]any) (Operation, error) {
	var out struct {
		Operation Operation `json:"operation"`
	}
	err := c.Post(ctx, "/operations", body, &out)
	return out.Operation, err
}

// GetOperation reads an operation by its id: GET /operations/{id}.
func GetOperation(c *Client) func(context.Context, string) (Operation, error) {
	return func(ctx context.Context, id string) (Operation, error) {
		var op Operation
		err := c.Get(ctx, "/operations/"+url.PathEscape(id), nil, &op)
		return op, err
	}
}

// ListedOperation reads an operation in GET /operations: the only route that brings the manager's updates up to date.
func ListedOperation(c *Client) func(context.Context, string) (Operation, error) {
	return func(ctx context.Context, id string) (Operation, error) {
		var out struct {
			Operations []Operation `json:"operations"`
		}
		if err := c.Get(ctx, "/operations", nil, &out); err != nil {
			return Operation{}, err
		}
		for _, op := range out.Operations {
			if op.ID == id {
				return op, nil
			}
		}
		return Operation{}, fmt.Errorf("the manager lists no operation %s", id)
	}
}

// FollowOptions are how Follow reads; Sleep is injected so that tests need no real time.
type FollowOptions struct {
	Poll     time.Duration
	Sleep    func(context.Context, time.Duration) error // ends with the context's error when it is done
	Progress func(Operation)                            // called with the record each time a step's status changes
	// WaitOut, when set, has every failed read waited out until the context ends, not only the transient ones (the
	// manager's update replaces the API: its routes may answer anything for a moment); it is told each error whose
	// message it was not told yet.
	WaitOut func(error)
}

// refusedAfter is how many reads of an operation may fail for a reason that will not pass (a 403 or 404, the
// credentials, an unreadable answer) before it is given up: a read that succeeds starts the count again, a transient
// error between two refusals does not. A network error, 429 or 5xx is waited out: the operation runs in the manager,
// and the context bounds the wait.
const refusedAfter = 3

// Follow reads the operation id with get, at once then every Poll, until it is no longer running, and gives its last
// record. Progress is called when a step's status changes (a step not seen yet counts as pending). It ends with the
// error of the reads given up on (none with WaitOut), or with the context's error when it is done, the last record read
// returned with it.
func Follow(ctx context.Context, get func(context.Context, string) (Operation, error), id string, o FollowOptions) (Operation, error) {
	var last Operation
	seen := map[int]string{}  // the steps' statuses, by index
	told := map[string]bool{} // the errors WaitOut was told, by message
	for failures := 0; ; {
		op, err := get(ctx, id)
		switch {
		case err == nil:
			failures, last = 0, op
			if stepsChanged(seen, op) && o.Progress != nil {
				o.Progress(op)
			}
			if op.Status != "running" {
				return op, nil
			}
		case ctx.Err() != nil:
			return last, ctx.Err()
		case o.WaitOut != nil:
			if msg := err.Error(); !told[msg] {
				told[msg] = true
				o.WaitOut(err)
			}
		case !Transient(err):
			if failures++; failures >= refusedAfter {
				return last, err
			}
		}
		if err := o.Sleep(ctx, o.Poll); err != nil {
			return last, err
		}
	}
}

// stepsChanged records op's step statuses in seen and tells whether one differs from what it held.
func stepsChanged(seen map[int]string, op Operation) bool {
	changed := false
	for i, s := range op.Steps {
		before, ok := seen[i]
		if !ok {
			before = "pending"
		}
		if s.Status != before {
			changed = true
		}
		seen[i] = s.Status
	}
	return changed
}

// Transient tells whether err is worth waiting out: a network error, 429 or 5xx. Any other error (the credentials, an
// answer that cannot be read, a 4xx refusal) will not pass by itself.
func Transient(err error) bool {
	var ne net.Error
	var ue *url.Error
	var ae *APIError
	switch {
	case errors.As(err, &ae):
		return ae.Status == http.StatusTooManyRequests || ae.Status >= 500
	case errors.As(err, &ue), errors.As(err, &ne):
		return true
	}
	return false
}

// MayHaveStarted tells whether a failed start leaves the operation possibly created in the manager: a 5xx, a transport
// error, or a 2xx answer that cannot be read (a 4xx refusal, or an error before the request is sent, did not start it).
func MayHaveStarted(err error) bool {
	var unreadable *unreadableError
	if errors.Is(err, ErrNotSent) {
		return false
	}
	if errors.As(err, &unreadable) {
		return true
	}
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Status >= 500
	}
	var ne net.Error
	var ue *url.Error
	return errors.As(err, &ue) || errors.As(err, &ne)
}

// OffboardResult is what an offboarding left as it was, as the manager keeps it on the operation (`result`, absent when
// the router named nothing): the backends a forced one left down, what could not be given back or what their owner puts
// back, and the instances still on a fallback type.
type OffboardResult struct {
	Left         []LeftBackend `json:"left"`
	NotGivenBack []string      `json:"notGivenBack"`
	Fallbacks    []FallbackOn  `json:"fallbacks"`
}

// LeftBackend is a backend left down: its kind and id as the workload's status names its backends, a Google Cloud one's
// with its zone or region.
type LeftBackend struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Location string `json:"location"`
}

// FallbackOn is an instance or a VM still on a fallback type: its own type (from) and the one it runs on (to).
type FallbackOn struct {
	Instance string `json:"instance"`
	From     string `json:"from"`
	To       string `json:"to"`
}

// OfferForce is what follows an offboarding that failed because the workload's wake did not come, on both subtrees.
const OfferForce = "Offboard it anyway with --force: its backends are then left down."

// Forced tells that the manager took an offboarding's force: its input records it. A manager before the forced
// offboarding ignores the field, and its operation's input has none.
func (o Operation) Forced() bool {
	var in struct {
		Input struct {
			Force bool `json:"force"`
		} `json:"input"`
	}
	return json.Unmarshal(o.raw, &in) == nil && in.Input.Force
}

// Offboarded is what the operation's offboarding left as it was: its result, empty when the manager kept none.
func (o Operation) Offboarded() OffboardResult {
	var out struct {
		Result OffboardResult `json:"result"`
	}
	_ = json.Unmarshal(o.raw, &out)
	return out.Result
}

// String names a backend left down as the gcp subtree names its own: "instance vm-1 (europe-west2-b)", "rds-instance shop-db".
func (b LeftBackend) String() string {
	name := strings.TrimSpace(b.Kind + " " + b.ID)
	if b.Location != "" {
		name += " (" + b.Location + ")"
	}
	return name
}

// OnFallbackText says an instance (noun: "instance" on AWS, "VM" on Google Cloud) that an offboarding leaves on a fallback
// type: nothing of Dormeto's gives it its own back afterwards.
func OnFallbackText(noun string, f FallbackOn) string {
	return fmt.Sprintf("%s %s is on %s, its own is %s: it keeps %s until you change it by hand", noun, f.Instance, f.To, f.From, f.To)
}

// Lines are what is said of a result under its offboarding's line, in the form of `dormeto gcp workloads offboard --force`:
// "left down: <backends>", "! <sentence>" for each thing not given back or to put back, and each instance still on a
// fallback type (a VM for cloud "gcp"), by its name. None for an offboarding that left nothing.
func (r OffboardResult) Lines(cloud string) []string {
	var lines []string
	if len(r.Left) > 0 {
		names := make([]string, len(r.Left))
		for i, b := range r.Left {
			names[i] = b.String()
		}
		lines = append(lines, "left down: "+strings.Join(names, ", "))
	}
	for _, s := range r.NotGivenBack {
		lines = append(lines, "! "+s)
	}
	noun := "instance"
	if cloud == "gcp" {
		noun = "VM"
	}
	for _, f := range slices.SortedFunc(slices.Values(r.Fallbacks), func(a, b FallbackOn) int { return strings.Compare(a.Instance, b.Instance) }) {
		lines = append(lines, OnFallbackText(noun, f))
	}
	return lines
}

// NotGivenBackEnd is what ends, with exit 1, an offboarding whose router could not give something back, on both subtrees.
func NotGivenBackEnd(workload string) string {
	return fmt.Sprintf("What the router could not give back is yours to change: workload %s is offboarded, and no rerun reaches it.", workload)
}
