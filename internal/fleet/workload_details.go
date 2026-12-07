package fleet

// What the manager says of one workload (GET /iam/workloads/{router}/{id}, …/history, …/idle-window) and the text
// `dormeto aws workloads show|history|idle-window` print, as the dashboard's workload view and its History and Idle window
// cards show it. The commands print the answers as the API sent them under --json.

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Dormeto/cli/internal/schedule"
)

// WorkloadType is a workload's type and why (set on it, from its tags or from its backends).
type WorkloadType struct {
	Name    *string `json:"name"`
	From    *string `json:"from"`
	Missing string  `json:"missing"`
}

// WorkloadDetails is the answer of GET /iam/workloads/{router}/{id}: the router's `status` action spread with the
// manager's fields; what the CLI prints of it (the rest is in --json).
type WorkloadDetails struct {
	WorkloadID string            `json:"workloadId"`
	Name       string            `json:"name"`
	State      string            `json:"state"`
	UpdatedAt  string            `json:"updatedAt"`
	URL        string            `json:"url"`
	Cloud      string            `json:"cloud"`
	Account    string            `json:"account"`
	Region     string            `json:"region"`
	Tags       map[string]string `json:"tags"`
	Router     struct {
		Version string `json:"version"`
		Build   string `json:"build"`
	} `json:"router"`
	Failure *struct {
		Kind    string `json:"kind"`
		Step    string `json:"step"`
		Message string `json:"message"`
	} `json:"failure"`
	Settings struct {
		IdleMinutes        *int `json:"idleMinutes"`
		WaitSeconds        *int `json:"waitSeconds"`
		DrainSeconds       *int `json:"drainSeconds"`
		WakeTimeoutSeconds *int `json:"wakeTimeoutSeconds"`
		MaxHolders         *int `json:"maxHolders"`
		FailedRetrySeconds *int `json:"failedRetrySeconds"` // routers 0.37.0 and later
		// A standalone workload's idle signals: a threshold or "off" (idleMetric: a metric or "off").
		IdleCPUPercent   json.RawMessage `json:"idleCpuPercent"`
		IdleNetworkBytes json.RawMessage `json:"idleNetworkBytes"`
		IdleMetric       json.RawMessage `json:"idleMetric"`
	} `json:"settings"`
	// A standalone workload: its kind ("standalone"), its resource, whether it is missing, its idle signals now and when
	// it may nap.
	Kind        string `json:"kind"`
	ResourceArn string `json:"resourceArn"`
	Resource    string `json:"resource"` // Google Cloud's: the resource's path
	// A failed standalone workload's retry: when the next wake is tried (empty: none coming).
	NextAttemptAt   string       `json:"nextAttemptAt"`
	ResourceMissing bool         `json:"resourceMissing"`
	Idle            []IdleSignal `json:"idle"`
	Nap             *NapEstimate `json:"nap"`
	// Settings at scale (routers 0.37.0): the level each setting comes from, and the workload's type.
	SettingsFrom map[string]string `json:"settingsFrom"`
	Type         *WorkloadType     `json:"type"`
	Description  *Description      `json:"description"`
	Hibernation  *Hibernation      `json:"hibernation"`
	Backends     *[]struct {
		Kind string `json:"kind"`
	} `json:"backends"`
	Pauses   []Pause         `json:"pauses"`
	Schedule json.RawMessage `json:"schedule"`
	schedule.Join
	Next           []NextEvent `json:"next"`
	MaintenanceDue string      `json:"maintenanceDue"`
	States7d       *struct {
		Totals map[string]int `json:"totals"`
	} `json:"states7d"`
	IdleHours7d *float64 `json:"idleHours7d"`
	Requests7d  *int     `json:"requests7d"`
	Costs       *struct {
		SavedShare *float64 `json:"savedShare"`
		Items      []struct {
			Hourly *float64 `json:"hourly"`
		} `json:"items"`
		Saved struct {
			USD           float64 `json:"usd"`
			Hours         float64 `json:"hours"`
			UnpricedHours float64 `json:"unpricedHours"`
		} `json:"saved"`
		Discounts *struct {
			Compute   float64 `json:"compute"`
			Databases float64 `json:"databases"`
		} `json:"discounts"`
	} `json:"costs"`
	Energy *struct {
		KWh       float64 `json:"kwh"`
		CO2Kg     float64 `json:"co2Kg"`
		Estimated int     `json:"estimated"`
	} `json:"energy"`
	// Its fallback instance types (machine types on Google Cloud), in the order a wake tries them; absent when it has none.
	FallbackInstanceTypes []string `json:"fallbackInstanceTypes"`
}

// monthHours is the hours of a month the dashboard prices a saving by.
const monthHours = 730

// DetailsMore is what one cloud's router answers of a workload beyond the shared details, in rows of their form: Rows after the
// workload's own (Google Cloud's load balancer, URL map, backend services, hosts and backends…), Settings after its settings'.
// A row with an empty value is left out.
type DetailsMore struct {
	Rows, Settings [][2]string
}

// Text is the workload as labelled lines (times in loc), then its settings, pauses, schedule, last 7 days and costs.
func (d WorkloadDetails) Text(router string, loc *time.Location) string {
	return d.TextWith(router, loc, DetailsMore{})
}

// IdleSignal is one of a standalone workload's idle signals as its router reads it: its value under below since
// underSince, or why it does not apply; From the level of its setting.
type IdleSignal struct {
	Signal     string   `json:"signal"`
	Below      *float64 `json:"below"`
	Value      *float64 `json:"value"`
	UnderSince *string  `json:"underSince"`
	Applies    bool     `json:"applies"`
	Reason     string   `json:"reason"`
	From       string   `json:"from"`
}

// NapEstimate is when a standalone workload may nap: from EligibleAt, at the latest LatestAt.
type NapEstimate struct {
	EligibleAt string `json:"eligibleAt"`
	LatestAt   string `json:"latestAt"`
	InSeconds  *int   `json:"inSeconds"`
}

// TextWith is Text with a cloud's own rows, more, among the shared ones.
func (d WorkloadDetails) TextWith(router string, loc *time.Location, more DetailsMore) string {
	if d.Kind == KindStandalone {
		return d.standaloneText(router, loc)
	}
	state := d.State
	if d.UpdatedAt != "" {
		state += " since " + When(d.UpdatedAt, loc)
	}
	var failure string
	if f := d.Failure; f != nil && d.State == "FAILED" {
		failure = fmt.Sprintf("%s failed (%s): %s", orElse(f.Step, "wake"), orElse(f.Kind, "unknown"), f.Message)
	}
	version := d.Router.Version
	if version != "" && d.Router.Build != "" {
		version += " (build " + d.Router.Build + ")"
	}
	var tags []string
	for _, k := range sortedKeys(d.Tags) {
		tags = append(tags, k+"="+d.Tags[k])
	}
	var b strings.Builder
	b.WriteString(Labelled(append([][2]string{
		{"workload", router + "/" + d.WorkloadID}, {"name", d.Name}, {"state", state}, {"failure", failure}, {"url", d.URL},
		{"cloud", CloudName(d.Cloud)}, {accountLabel(d.Cloud), d.Account}, {"region", d.Region}, {"router version", version}, {"tags", strings.Join(tags, ", ")},
	}, more.Rows...)))
	b.WriteString(d.Description.block(loc))
	section := func(title, text string) {
		if text != "" {
			b.WriteString("\n" + title + "\n" + text)
		}
	}
	section("settings", d.settingsText(more.Settings))
	var pauses []string
	for _, p := range d.Pauses {
		pauses = append(pauses, "  "+PauseText(p, loc)+"\n")
	}
	section("pauses", strings.Join(pauses, ""))
	section("schedule", d.scheduleText())
	section("last 7 days", d.weekText())
	section("costs", d.costsText())
	return b.String()
}

func (d WorkloadDetails) settingsText(more [][2]string) string {
	s := d.Settings
	n := func(v *int, format func(int) string) string {
		if v == nil {
			return ""
		}
		return format(*v)
	}
	var hibernate, instances string
	if h := d.Hibernation; h != nil {
		hibernate, instances = h.Text(), h.Readiness()
		if h.FreshBoot && !h.Unknown {
			hibernate += "\n" + freshBootText
		}
		if !d.hasInstanceBackend() {
			hibernate, instances = notApplyText, ""
		}
	}
	// Each value with the level it comes from, when the router says (routers 0.37.0).
	from := func(key, value string) string {
		if value == "" || d.SettingsFrom[key] == "" {
			return value
		}
		return value + " (" + d.sourceText(d.SettingsFrom[key]) + ")"
	}
	return block(Labelled(append([][2]string{
		{"type", d.typeText()},
		{"idle window", from("idleMinutes", n(s.IdleMinutes, func(v int) string { return fmt.Sprintf("%d min", v) }))},
		{"hold", from("waitSeconds", n(s.WaitSeconds, func(v int) string { return Seconds(v) }))},
		{"drain", from("drainSeconds", n(s.DrainSeconds, func(v int) string { return Seconds(v) }))},
		{"wake timeout", from("wakeTimeoutSeconds", n(s.WakeTimeoutSeconds, func(v int) string { return Seconds(v) }))},
		{"held requests", from("maxHolders", n(s.MaxHolders, func(v int) string { return fmt.Sprintf("≤ %d", v) }))},
		{"retry after a failed wake", from("failedRetrySeconds", n(s.FailedRetrySeconds, func(v int) string { return Seconds(v) }))},
		{"hibernate", hibernate}, {"hibernate readiness", instances}, d.fallbackTypesRow(),
	}, more...)))
}

// fallbackTypesRow is the workload's fallback types as the manager's view carries them, by their cloud's name; no row for none.
func (d WorkloadDetails) fallbackTypesRow() [2]string {
	label := "fallback instance types"
	if d.Cloud == "gcp" {
		label = "fallback machine types"
	}
	return [2]string{label, strings.Join(d.FallbackInstanceTypes, ", ")}
}

// sourceText is a level in a few words, as the dashboard says it.
func (d WorkloadDetails) sourceText(level string) string {
	var name *string
	if d.Type != nil {
		name = d.Type.Name
	}
	return SourceText(level, name)
}

// SourceText is a level in a few words: the type's name for "type", and fixed on Google Cloud for "fixed" (AWS fixes none).
func SourceText(level string, typeName *string) string {
	switch level {
	case "workload":
		return "set on this workload"
	case "type":
		if typeName != nil {
			return "type " + *typeName
		}
		return "its type"
	case "default":
		return "built-in"
	case "fixed":
		return "fixed on Google Cloud"
	}
	return level
}

// typeText is the workload's type and why, empty from a router before 0.37.0.
func (d WorkloadDetails) typeText() string { return d.Type.Text() }

// Text is a type and why, empty for none given (a router before 0.37.0).
func (t *WorkloadType) Text() string {
	if t == nil {
		return ""
	}
	lost := ""
	if t.Missing != "" {
		lost = " (its type " + t.Missing + " no longer exists)"
	}
	if t.Name == nil {
		return "none" + lost
	}
	why := map[string]string{"workload": "set on this workload", "tags": "from its tags", "backends": "from its backends"}
	from := ""
	if t.From != nil {
		from = why[*t.From]
	}
	if from == "" {
		return *t.Name + lost
	}
	return *t.Name + " (" + from + ")" + lost
}

// hasInstanceBackend is whether the workload has an EC2 instance outside an Auto Scaling group, the only backend that hibernates. A router
// that lists no backends is not known to have none.
func (d WorkloadDetails) hasInstanceBackend() bool {
	if d.Backends == nil {
		return true
	}
	for _, b := range *d.Backends {
		if b.Kind == "instance" {
			return true
		}
	}
	return false
}

// scheduleText is the schedule as `schedule show` prints it, without the target's line; "" when the router
// does not report one.
func (d WorkloadDetails) scheduleText() string {
	if len(d.Schedule) == 0 {
		return ""
	}
	if string(d.Schedule) == "null" {
		return "  none\n"
	}
	var s ScheduleView
	if json.Unmarshal(d.Schedule, &s) != nil {
		return ""
	}
	loc, note := ZoneOf(s.TimeZone)
	var b strings.Builder
	if s.TimeZone != "" {
		fmt.Fprintf(&b, "  time zone %s\n", s.TimeZone)
	}
	s.lines(&b, note, d.Line(), false)
	s.PrintNext(&b, loc, d.Next, d.MaintenanceDue)
	return b.String()
}

func (d WorkloadDetails) weekText() string {
	var rows [][2]string
	if d.States7d != nil {
		rows = append(rows, [2]string{"states", StatesShare(d.States7d.Totals)})
	}
	if d.IdleHours7d != nil {
		idle := strconv.FormatFloat(*d.IdleHours7d, 'f', -1, 64)
		if d.Requests7d != nil {
			idle += fmt.Sprintf(" (%d %s)", *d.Requests7d, Plural(*d.Requests7d, "request"))
		}
		rows = append(rows, [2]string{"idle hours", idle})
	}
	return block(Labelled(rows))
}

func (d WorkloadDetails) costsText() string {
	var rows [][2]string
	if c := d.Costs; c != nil {
		saved := fmt.Sprintf("%s, %s asleep", USD(c.Saved.USD), hours(c.Saved.Hours))
		if c.Saved.UnpricedHours > 0 {
			saved += ", " + hours(c.Saved.UnpricedHours) + " not priced"
		}
		var hourly float64
		priced := false
		for _, i := range c.Items {
			if i.Hourly != nil {
				hourly += *i.Hourly
				priced = true
			}
		}
		var base, month string
		if priced {
			base = fmt.Sprintf("$%.4f an hour", hourly)
			if c.SavedShare != nil {
				month = USD(hourly*monthHours**c.SavedShare) + " a month at the rate of the last 30 days"
			}
		}
		var discounts string
		if c.Discounts != nil {
			discounts = fmt.Sprintf("compute %s%%, databases %s%%", num(c.Discounts.Compute), num(c.Discounts.Databases))
		}
		rows = append(rows, [2]string{"saved (30 days)", saved}, [2]string{"base cost", base}, [2]string{"saving", month}, [2]string{"discounts", discounts})
	}
	if e := d.Energy; e != nil && e.Estimated > 0 {
		rows = append(rows, [2]string{"energy not used", fmt.Sprintf("%.1f kWh, %.2f kg CO2 (estimate)", e.KWh, e.CO2Kg)})
	}
	return block(Labelled(rows))
}

// WorkloadHistory is the answer of GET /iam/workloads/{router}/{id}/history: the manager's historyView with the entries
// it was computed from.
type WorkloadHistory struct {
	From   string         `json:"from"`
	To     string         `json:"to"`
	Totals map[string]int `json:"totals"`
	Wakes  struct {
		Count    int  `json:"count"`
		Failed   int  `json:"failed"`
		MedianMs *int `json:"medianMs"`
		MaxMs    *int `json:"maxMs"`
	} `json:"wakes"`
	Entries   []HistoryEntry `json:"entries"`
	Truncated bool           `json:"truncated"`
	Savings   *struct {
		USD       float64           `json:"usd"`
		Items     []json.RawMessage `json:"items"`
		Unpriced  []json.RawMessage `json:"unpriced"`
		Discounts json.RawMessage   `json:"discounts"`
	} `json:"savings"`
}

// HistoryEntry is a change of state: what it was, what started it, how long a wake took.
type HistoryEntry struct {
	From       *string `json:"from"`
	To         string  `json:"to"`
	At         string  `json:"at"`
	Cause      string  `json:"cause"`
	By         string  `json:"by"`
	Inferred   bool    `json:"inferred"`
	DurationMs int     `json:"durationMs"`
	Failure    *struct {
		Message string `json:"message"`
	} `json:"failure"`
}

// maxTransitions is how many changes the history prints, the latest.
const maxTransitions = 50

var causes = map[string]string{
	"normal": "a request", "probe": "the waiting page's check", "header": "a request with the x-dormeto-wake header",
	"admin": "the router's admin page", "rule-issues": "its rules, which the router could not switch",
	"idle": "the idle check (no request for its idle window)", "pending-wake": "a request during the nap",
	"paused": "a pause during the nap", "wake-failed": "the wake failed", "nap-failed": "the nap failed",
	"wake-stuck": "the wake stopped (its invocation ended)", "nap-stuck": "the nap stopped (its invocation ended)",
	"invoke-failed": "the controller could not be invoked", "failed-released": "released after its idle window (the wake had failed)",
	"schedule": "a scheduled window", "maintenance": "the maximum nap (a maintenance wake)", "recovered": "recovered, seen at a check",
	"external-start": "started outside Dormeto", "external-stop": "stopped outside Dormeto",
}

// causeText is what started a state in words, as the dashboard's history writes it ("" when it does not say).
func causeText(e HistoryEntry) string {
	switch {
	case e.From == nil:
		return "first seen by the manager"
	case e.Inferred:
		return "seen at a check (its event was lost)"
	case e.Cause == "":
		return ""
	}
	who := ""
	if e.By != "" && e.By != "dormeto" {
		who = " by " + e.By
	}
	switch {
	case e.Cause == "manager":
		return map[bool]string{true: "napped", false: "woken"}[e.To == "NAPPING"] + " from the manager" + who
	case e.Cause == "pause":
		return "woken for a pause" + who
	case strings.HasPrefix(e.Cause, "rule "):
		return "the wake rule " + strings.TrimPrefix(e.Cause, "rule ")
	}
	return orElse(causes[e.Cause], e.Cause) + who
}

// Text is the period, the time in each state, the wakes and the savings, then the latest changes (newest first) with
// what started each and, for a wake, how long it took.
func (h WorkloadHistory) Text(loc *time.Location) string {
	var known int
	for state, s := range h.Totals {
		if state != "UNKNOWN" {
			known += s
		}
	}
	states := StatesShare(h.Totals)
	if known == 0 {
		states = "no history in this period yet: it starts when the manager first sees the workload"
	}
	wakes := "no wake"
	if w := h.Wakes; w.Count > 0 {
		wakes = fmt.Sprintf("%d %s", w.Count, Plural(w.Count, "wake"))
		if w.MedianMs != nil {
			wakes += ", median " + Seconds(*w.MedianMs/1000)
		}
		if w.MaxMs != nil {
			wakes += ", longest " + Seconds(*w.MaxMs/1000)
		}
		if w.Failed > 0 {
			wakes += fmt.Sprintf(", %d failed", w.Failed)
		}
	}
	var saved string
	if s := h.Savings; s != nil {
		switch {
		case len(s.Items) > 0:
			saved = fmt.Sprintf("saved about %s (estimate", USD(s.USD))
			if len(s.Discounts) > 0 && string(s.Discounts) != "null" {
				saved += ", after discounts"
			}
			saved += ")"
			if len(s.Unpriced) > 0 {
				saved += ", part not priced"
			}
		case len(s.Unpriced) > 0:
			saved = "savings not priced yet"
		}
	}
	var truncated string
	if h.Truncated {
		truncated = "more than 5000 changes in this period: only the latest are known, the time before them is not"
	}
	out := Labelled([][2]string{{"period", When(h.From, loc) + " to " + When(h.To, loc)}, {"states", states}, {"wakes", wakes}, {"savings", saved}, {"note", truncated}})
	if len(h.Entries) == 0 {
		return out
	}
	rows := [][]string{{"TIME", "STATE", "CAUSE", "DURATION"}}
	entries := slices.Clone(h.Entries)
	slices.Reverse(entries)
	for i, e := range entries {
		if i == maxTransitions {
			break
		}
		cause := causeText(e)
		if e.Failure != nil && e.Failure.Message != "" {
			cause += ": " + e.Failure.Message
		}
		var took string
		if e.DurationMs > 0 {
			took = Seconds(e.DurationMs / 1000)
		}
		rows = append(rows, []string{When(e.At, loc), e.To, orNone(cause), took})
	}
	out += "\n" + Table(rows)
	if n := len(entries) - maxTransitions; n > 0 {
		out += fmt.Sprintf("%d earlier %s: --json has them\n", n, Plural(n, "change"))
	}
	return out
}

// IdleWindowAdvice is the answer of GET /iam/workloads/{router}/{id}/idle-window: the last 14 days of requests replayed
// against idle windows, priced as savings.
type IdleWindowAdvice struct {
	ComputedAt  string   `json:"computedAt"`
	To          string   `json:"to"`
	Current     int      `json:"current"`
	Recommended int      `json:"recommended"`
	WakeSeconds *float64 `json:"wakeSeconds"`
	Priced      bool     `json:"priced"`
	Windows     []struct {
		Minutes           int      `json:"minutes"`
		AsleepHours       float64  `json:"asleepHours"`
		USDMonth          *float64 `json:"usdMonth"`
		WakesPerDay       float64  `json:"wakesPerDay"`
		WaitSecondsPerDay *float64 `json:"waitSecondsPerDay"`
	} `json:"windows"`
	Actual struct {
		Wakes         int  `json:"wakes"`
		ReplayedWakes int  `json:"replayedWakes"`
		Noisy         bool `json:"noisy"`
	} `json:"actual"`
	WakerTargetGroup bool `json:"wakerTargetGroup"`
	// Estimated is set for a Google Cloud workload: the waker's requests are counted (Google's counts are estimates).
	Estimated bool `json:"estimated"`
}

// perDay is a number a day: whole from 10, one decimal below.
func perDay(n float64) string {
	if n >= 10 {
		return strconv.FormatFloat(float64(int(n+0.5)), 'f', -1, 64)
	}
	return strconv.FormatFloat(float64(int(n*10+0.5))/10, 'f', -1, 64)
}

// sentence compares the recommended window with the current one, as the dashboard writes it.
func (a IdleWindowAdvice) sentence() string {
	if a.Recommended == a.Current {
		return fmt.Sprintf("the current window, %d minutes, is the recommended one", a.Current)
	}
	var r, c *int
	for i, w := range a.Windows {
		if w.Minutes == a.Recommended {
			r = &i
		}
		if w.Minutes == a.Current {
			c = &i
		}
	}
	if r == nil || c == nil {
		return fmt.Sprintf("recommended: %d minutes", a.Recommended)
	}
	rw, cw := a.Windows[*r], a.Windows[*c]
	var gain string
	if a.Priced && rw.USDMonth != nil && cw.USDMonth != nil {
		diff := *rw.USDMonth - *cw.USDMonth
		gain = fmt.Sprintf("saves about %s a month %s than now", USD(abs(diff)), map[bool]string{true: "more", false: "less"}[diff >= 0])
	} else {
		diff := rw.AsleepHours - cw.AsleepHours
		gain = fmt.Sprintf("about %s %s hours asleep a day", perDay(abs(diff)), map[bool]string{true: "more", false: "fewer"}[diff >= 0])
	}
	more := rw.WakesPerDay - cw.WakesPerDay
	wakes := "the same wakes"
	if more != 0 {
		wakes = fmt.Sprintf("%s %s wakes a day", perDay(abs(more)), map[bool]string{true: "more", false: "fewer"}[more > 0])
	}
	var wait string
	if more > 0 && a.WakeSeconds != nil {
		wait = fmt.Sprintf(" (about %d seconds each)", int(*a.WakeSeconds+0.5))
	}
	return fmt.Sprintf("recommended: %d minutes, %s, with %s%s", a.Recommended, gain, wakes, wait)
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

// Text is the advice as text: the sentence, the windows tried (savings a month, or hours asleep a day when nothing is
// priced, wakes and wait a day) and the notes the dashboard gives under them. target is the command's
// <router>/<workload>, named in the way to change the window; cloud is the workload's (aws or gcp), whose resources the
// notes name.
func (a IdleWindowAdvice) Text(target, cloud string, loc *time.Location) string {
	google := CloudName(cloud) == "gcp"
	measure := "ASLEEP A DAY"
	if a.Priced {
		measure = "SAVINGS A MONTH"
	}
	rows := [][]string{{"WINDOW", measure, "WAKES A DAY", "WAIT A DAY"}}
	quiet := len(a.Windows) > 0
	for _, w := range a.Windows {
		name := fmt.Sprintf("%d min", w.Minutes)
		var marks []string
		if w.Minutes == a.Current {
			marks = append(marks, "current")
		}
		if w.Minutes == a.Recommended {
			marks = append(marks, "recommended")
		}
		if len(marks) > 0 {
			name += " (" + strings.Join(marks, ", ") + ")"
		}
		value := strconv.FormatFloat(float64(int(w.AsleepHours*10+0.5))/10, 'f', -1, 64) + " h"
		if a.Priced {
			value = none
			if w.USDMonth != nil {
				value = USD(*w.USDMonth)
			}
		}
		wait := none
		if w.WaitSecondsPerDay != nil {
			wait = Seconds(int(*w.WaitSecondsPerDay + 0.5))
		}
		rows = append(rows, []string{name, value, perDay(w.WakesPerDay), wait})
		quiet = quiet && w.WakesPerDay == 0 && w.AsleepHours >= 23.5
	}
	out := Labelled([][2]string{{"idle window", fmt.Sprintf("current %d min, recommended %d min", a.Current, a.Recommended)}}) +
		a.sentence() + "\n\n" + Table(rows)
	var notes []string
	if quiet {
		notes = append(notes, "no request in 14 days: the workload sleeps whatever the window")
	}
	if a.Actual.Noisy {
		notes = append(notes, fmt.Sprintf("the replay counts %d wakes over the 14 days for %d that happened: requests the waker ignores (scanners, no-wake rules, IP lists) count here as wakes, so real wakes are fewer", a.Actual.ReplayedWakes, a.Actual.Wakes))
	}
	if a.WakeSeconds == nil {
		notes = append(notes, "no wake measured yet: the visitors' wait is unknown")
	}
	if !a.WakerTargetGroup {
		what := "the waker target group was not found"
		if google {
			what = "the waker backend service's requests were not found"
		}
		notes = append(notes, what+": only the requests while awake are replayed")
	}
	if a.Estimated {
		notes = append(notes, "Google's request counts are estimates.")
	}
	if !a.Priced {
		notes = append(notes, "nothing priced yet (no nap described, or an item without a price): hours asleep instead of dollars")
	}
	change := fmt.Sprintf("to change it: dormeto aws workloads settings %s --idle-minutes %d", target, a.Recommended)
	if !google {
		// Terraform onboards AWS workloads only: a Google Cloud workload has no module to name.
		change += " (a workload onboarded with Terraform: idle_minutes in its module)"
	}
	notes = append(notes, change,
		"every request counts as activity and as a wake; computed "+When(a.ComputedAt, loc)+", from the 14 days to "+When(a.To, loc))
	return out + "\n" + strings.Join(notes, "\n") + "\n"
}

// stateOrder is the order the states are listed in, the others (and UNKNOWN) after it.
var stateOrder = []string{"ASLEEP", "AWAKE", "WAKING", "NAPPING", "FAILED"}

// StatesShare is the seconds per state as shares of the total, in whole percent: "ASLEEP 71%, AWAKE 24%".
func StatesShare(totals map[string]int) string {
	total := 0
	for _, s := range totals {
		total += s
	}
	if total == 0 {
		return ""
	}
	keys := sortedKeys(totals)
	slices.SortStableFunc(keys, func(a, b string) int {
		rank := func(s string) int {
			if i := slices.Index(stateOrder, s); i >= 0 {
				return i
			}
			if s == "UNKNOWN" {
				return len(stateOrder) + 1
			}
			return len(stateOrder)
		}
		return rank(a) - rank(b)
	})
	var parts []string
	for _, k := range keys {
		if totals[k] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d%%", k, int(float64(totals[k])/float64(total)*100+0.5)))
		}
	}
	return strings.Join(parts, ", ")
}

// Seconds is a duration as the dashboard writes it: 45 s, 3 min 5 s, 2 h 10 min.
func Seconds(s int) string {
	switch m := s / 60; {
	case s < 60:
		return fmt.Sprintf("%d s", s)
	case m < 60 && s%60 != 0:
		return fmt.Sprintf("%d min %d s", m, s%60)
	case m < 60:
		return fmt.Sprintf("%d min", m)
	case m%60 != 0:
		return fmt.Sprintf("%d h %d min", m/60, m%60)
	default:
		return fmt.Sprintf("%d h", m/60)
	}
}

// USD is dollars with thousands grouped and cents: $1,234.50.
func USD(v float64) string {
	s := fmt.Sprintf("%.2f", abs(v))
	whole, cents, _ := strings.Cut(s, ".")
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	return map[bool]string{true: "-", false: ""}[v < 0] + "$" + whole + "." + cents
}

// hours is a number of hours, "300 hours", whole when it is; "1 hour" alone is singular.
func hours(h float64) string {
	n := num(h)
	if n == "1" {
		return n + " hour"
	}
	return n + " hours"
}

// num is a number without trailing zeros, one decimal at most.
func num(f float64) string {
	return strconv.FormatFloat(float64(int(f*10+0.5))/10, 'f', -1, 64)
}

// block is a section's lines indented, "" for none.
func block(lines string) string {
	if lines == "" {
		return ""
	}
	return indent(lines)
}

// standaloneText is a standalone workload: its resource (missing, when its router says so), no URL, no waker; its
// settings with the idle signals, each signal now, when it may nap, then the pauses, schedule, last 7 days and costs.
func (d WorkloadDetails) standaloneText(router string, loc *time.Location) string {
	state := d.State
	if d.UpdatedAt != "" {
		state += " since " + When(d.UpdatedAt, loc)
	}
	var failure string
	if f := d.Failure; f != nil && d.State == "FAILED" {
		failure = fmt.Sprintf("%s failed (%s): %s", orElse(f.Step, "wake"), orElse(f.Kind, "unknown"), f.Message)
	}
	version := d.Router.Version
	if version != "" && d.Router.Build != "" {
		version += " (build " + d.Router.Build + ")"
	}
	var tags []string
	for _, k := range sortedKeys(d.Tags) {
		tags = append(tags, k+"="+d.Tags[k])
	}
	// A failed one is retried until it succeeds or a person naps it (both clouds' routers).
	var retry string
	if d.State == "FAILED" {
		retry = "none coming: held (a pause, a nap window, its resource missing), or a person's nap asked"
		if d.NextAttemptAt != "" {
			retry = "next attempt " + When(d.NextAttemptAt, loc) + ", until it succeeds or a person naps it"
		}
	}
	resource := d.ResourceArn
	if resource == "" {
		resource = d.Resource
	}
	if d.ResourceMissing {
		resource += " (resource missing)"
	}
	var b strings.Builder
	b.WriteString(Labelled([][2]string{
		{"workload", router + "/" + d.WorkloadID}, {"name", d.Name}, {"kind", KindStandalone}, {"resource", resource}, {"state", state}, {"failure", failure}, {"retry", retry},
		{"cloud", CloudName(d.Cloud)}, {accountLabel(d.Cloud), d.Account}, {"region", d.Region}, {"router version", version}, {"tags", strings.Join(tags, ", ")},
	}))
	b.WriteString(d.Description.block(loc))
	section := func(title, text string) {
		if text != "" {
			b.WriteString("\n" + title + "\n" + text)
		}
	}
	from := func(key, value string) string {
		if value == "" || d.SettingsFrom[key] == "" {
			return value
		}
		return value + " (" + d.sourceText(d.SettingsFrom[key]) + ")"
	}
	s := d.Settings
	// Its hibernation, as an HTTP workload's (an EC2 instance's only).
	var hibernate, instances string
	if h := d.Hibernation; h != nil {
		hibernate, instances = h.Text(), h.Readiness()
		if h.FreshBoot && !h.Unknown {
			hibernate += "\n" + freshBootText
		}
		if !d.hasInstanceBackend() {
			hibernate, instances = notApplyText, ""
		}
	}
	minutes := ""
	if s.IdleMinutes != nil {
		minutes = fmt.Sprintf("%d min", *s.IdleMinutes)
	}
	timeout := ""
	if s.WakeTimeoutSeconds != nil {
		timeout = Seconds(*s.WakeTimeoutSeconds)
	}
	section("settings", block(Labelled([][2]string{
		{"type", d.typeText()},
		{"idle window", from("idleMinutes", minutes)},
		{"wake timeout", from("wakeTimeoutSeconds", timeout)},
		{"idle CPU", from("idleCpuPercent", thresholdText(s.IdleCPUPercent, "%"))},
		{"idle network", from("idleNetworkBytes", thresholdText(s.IdleNetworkBytes, " bytes a minute"))},
		{"idle metric", from("idleMetric", metricText(s.IdleMetric))},
		{"hibernate", hibernate}, {"hibernate readiness", instances}, d.fallbackTypesRow(),
	})))
	var signals [][2]string
	for _, sig := range d.Idle {
		signals = append(signals, [2]string{signalName(sig.Signal), d.signalText(sig, loc)})
	}
	if n := d.Nap; n != nil {
		nap := "from " + When(n.EligibleAt, loc)
		if n.LatestAt != "" {
			nap += ", at the latest " + When(n.LatestAt, loc)
		}
		signals = append(signals, [2]string{"nap", nap})
	}
	section("idle signals", block(Labelled(signals)))
	var pauses []string
	for _, p := range d.Pauses {
		pauses = append(pauses, "  "+PauseText(p, loc)+"\n")
	}
	section("pauses", strings.Join(pauses, ""))
	section("schedule", d.scheduleText())
	section("last 7 days", d.weekText())
	section("costs", d.costsText())
	return b.String()
}

// signalName is a signal as the workload view names it.
func signalName(signal string) string {
	switch signal {
	case "cpu":
		return "CPU"
	case "network":
		return "network"
	case "metric":
		return "metric"
	}
	return signal
}

// signalText is a signal now: its value against its threshold and since when it is under, or why it does not apply;
// then its setting's level.
func (d WorkloadDetails) signalText(s IdleSignal, loc *time.Location) string {
	var text string
	switch {
	case !s.Applies && s.Reason == "off":
		text = "off"
	case !s.Applies:
		text = "not read: " + orElse(s.Reason, "unknown")
	default:
		value := "no value"
		if s.Value != nil {
			value = num(*s.Value)
		}
		below := "?"
		if s.Below != nil {
			below = num(*s.Below)
		}
		text = value + ", idle under " + below
		if s.UnderSince != nil && *s.UnderSince != "" {
			text += ", under since " + When(*s.UnderSince, loc)
		} else {
			text += ", not under"
		}
	}
	if s.From != "" {
		text += " (" + d.sourceText(s.From) + ")"
	}
	return text
}

// thresholdText is an idle signal's setting: its number and unit, or off; "" when not given.
func thresholdText(raw json.RawMessage, unit string) string {
	var v any
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil || v == nil {
		return ""
	}
	if f, ok := v.(float64); ok {
		return num(f) + unit
	}
	return fmt.Sprint(v)
}

// metricText is the custom idle metric: namespace/name statistic under below, or off; "" when not given.
func metricText(raw json.RawMessage) string {
	var v any
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil || v == nil {
		return ""
	}
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Sprint(v)
	}
	// Google Cloud's: Cloud Monitoring's metric type and aligner; AWS's: CloudWatch's namespace, name and statistic.
	text := fmt.Sprintf("%v/%v %v", m["namespace"], m["name"], m["statistic"])
	if kind, ok := m["type"].(string); ok {
		text = fmt.Sprintf("%s %v", kind, m["aligner"])
	}
	if below, ok := m["below"].(float64); ok {
		text += " under " + num(below)
	}
	return text
}
