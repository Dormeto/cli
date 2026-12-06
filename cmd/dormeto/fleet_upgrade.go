package main

// `dormeto aws routers upgrade` (every router of the manager) and `dormeto gcp routers upgrade` (its Google Cloud routers
// alone, an AWS router named there exiting 2), one run: the plan (routers upgraded, routers skipped and
// why), the confirmation, then one upgrade-router operation per router started in the manager and followed until it ends.
// Exit codes: 0 (also when the confirmation is declined: nothing started); 1 when an upgrade failed or did not start, the
// manager refused, a Google Cloud router named is one the manager does not upgrade, or --timeout stopped the following; 2 for a bad flag or argument, or no --yes without a terminal; 128 and the
// signal's number on a signal.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Dormeto/cli/internal/fleet"
	"github.com/Dormeto/cli/internal/install"
	"github.com/Dormeto/cli/internal/output"
)

// unfinishedHint is printed when upgrades are started whose end the run did not see.
const unfinishedHint = "the started upgrades go on in the manager: follow them in its Operations view"

// followEvery is how often an operation is read while it runs.
const followEvery = 5 * time.Second

// upgradeCommand is what differs between `dormeto aws routers upgrade` and `dormeto gcp routers upgrade`.
type upgradeCommand struct {
	short, long, all string
	gcp              bool // Google Cloud routers alone
}

func newRoutersUpgrade(f *fleetFlags, deps fleetDeps) *cobra.Command {
	return routersUpgradeCommand(f, deps, upgradeCommand{
		short: "Upgrade routers to the version available",
		long: "Upgrade the routers named, narrowed by the filters (--all takes neither: every router of the manager, AWS's and Google\n" +
			"Cloud's). A router written in Terraform, up to date, newer than the version available, of unknown version or busy with\n" +
			"an operation is skipped, and the reason printed. A Google Cloud router is upgraded when the manager says it can be\n" +
			"(installed --with upgrades, on Dormeto's image, with the access the release needs); otherwise it is skipped with the\n" +
			"manager's sentence, which ends with the command that upgrades it, and named, it stops the run with that sentence\n" +
			"before anything starts (exit 1). The plan is printed, then confirmed on a terminal (--yes without one; --dry-run stops\n" +
			"there). The upgrades run in the manager, at most --concurrency at once; Ctrl-C or --timeout stops the following, not\n" +
			"the upgrades.",
		all: "every router of the manager (takes no names nor filters)"})
}

// newGcpRoutersUpgrade is `dormeto gcp routers upgrade`: `dormeto aws routers upgrade`'s run on the manager's Google Cloud
// routers alone, the manager found as `dormeto gcp connect` finds it (--profile, --env, --api-url, and --manager-region for
// the fleet commands' --region, which dormeto gcp keeps for a Google Cloud region).
func newGcpRoutersUpgrade(deps fleetDeps) *cobra.Command {
	f := &fleetFlags{regionFlag: "manager-region"}
	cmd := routersUpgradeCommand(f, deps, upgradeCommand{
		short: "Upgrade Google Cloud routers to the version available, through the manager",
		long: "Upgrade the manager's Google Cloud routers named, narrowed by the filters (--all takes neither: every Google Cloud\n" +
			"router of the manager). An AWS router is never reached: it is not in the plan, and named, it stops the run before\n" +
			"anything starts (exit 2), with `dormeto aws routers upgrade`, which upgrades the routers of both clouds. A router up\n" +
			"to date, newer than the version available, of unknown version or busy with an operation is skipped, and the reason\n" +
			"printed. A Google Cloud router is upgraded when the manager says it can be (installed --with upgrades, on Dormeto's\n" +
			"image, with the access the release needs); otherwise it is skipped with the manager's sentence, which ends with the\n" +
			"command that upgrades it, and named, it stops the run with that sentence before anything starts (exit 1). The plan is\n" +
			"printed, then confirmed on a terminal (--yes without one; --dry-run stops there). The upgrades run in the manager, at\n" +
			"most --concurrency at once; Ctrl-C or --timeout stops the following, not the upgrades.\n\n" +
			"The manager is found with --profile, --env, --manager-region and --api-url. The other way to upgrade a Google Cloud\n" +
			"router is `dormeto gcp routers install`, which needs no manager and also changes the router's access.",
		all: "every Google Cloud router of the manager (takes no names nor filters)", gcp: true})
	cmd.SilenceUsage = true
	fl := cmd.Flags()
	fl.StringVar(&f.profile, "profile", "", "the AWS profile that reaches the manager (default: the SDK's)")
	fl.StringVar(&f.region, "manager-region", "", "the manager's AWS region (default: the profile's); --region is a Google Cloud region in dormeto gcp")
	bindManager(fl, &f.env, &f.apiURL)
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		fmt.Fprintln(c.ErrOrStderr(), err)
		return exitCode(2)
	})
	return cmd
}

// routersUpgradeCommand is the upgrade of the manager's routers, under aws or gcp.
func routersUpgradeCommand(f *fleetFlags, deps fleetDeps, u upgradeCommand) *cobra.Command {
	var (
		filters          = routerFilters{gcp: u.gcp}
		all, dryRun, yes bool
		asJSON           bool
		concurrency      int
		timeout          time.Duration
	)
	cmd := &cobra.Command{
		Use: "upgrade [<router>...]", Short: u.short,
		Long:          u.long,
		SilenceErrors: true,
		RunE: func(c *cobra.Command, names []string) error {
			sel, err := filters.selection(names, all, true)
			if err == nil && (concurrency < 1 || concurrency > 20) {
				err = usagef("--concurrency: %d is not from 1 to 20", concurrency)
			}
			if err == nil && timeout <= 0 {
				err = usagef("--timeout: %s is not a positive duration", timeout)
			}
			if err != nil {
				return finish(c, err)
			}
			return f.run(c, deps, func(ctx context.Context, api *fleet.Client) error {
				return runUpgrade(ctx, c, deps, api, sel, filters.tags, upgradeFlags{dryRun, yes, asJSON, concurrency, timeout, u.gcp})
			})
		},
	}
	filters.bind(cmd)
	fl := cmd.Flags()
	fl.BoolVar(&all, "all", false, u.all)
	fl.IntVar(&concurrency, "concurrency", 4, "how many upgrades run at once, from 1 to 20")
	fl.DurationVar(&timeout, "timeout", 60*time.Minute, "stop following the upgrades after this long (they go on in the manager)")
	fl.BoolVar(&dryRun, "dry-run", false, "print the plan and stop")
	fl.BoolVar(&yes, "yes", false, yesAlways)
	fl.BoolVar(&asJSON, "json", false, "print the result as JSON; the plan and progress go to stderr")
	return cmd
}

type upgradeFlags struct {
	dryRun, yes, asJSON bool
	concurrency         int
	timeout             time.Duration
	gcp                 bool // dormeto gcp routers upgrade: the Google Cloud routers alone
}

func runUpgrade(ctx context.Context, c *cobra.Command, deps fleetDeps, api *fleet.Client, sel fleet.Selection, tags []string, o upgradeFlags) error {
	var routers fleet.Routers
	if err := api.Get(ctx, "/routers", nil, &routers); err != nil {
		return err
	}
	if routers.Available == "" {
		return errors.New("the manager names no router version to upgrade to")
	}
	var tagged map[string]bool
	if len(sel.Tags) > 0 {
		var err error
		if tagged, err = taggedRouters(ctx, api, c, newRouterWarnings(c), tags); err != nil {
			return err
		}
	}
	// Under dormeto gcp, the Google Cloud routers alone: an AWS router is out of the selection, whatever --all or a filter
	// matches, and one named stops the run with its own command.
	all := routers.Rows
	if o.gcp {
		var google []fleet.Router
		var others []string
		for _, r := range all {
			switch {
			case r.Cloud == "gcp":
				google = append(google, r)
			case !slices.Contains(sel.Names, r.Name):
			case r.UnknownCloud():
				others = append(others, fmt.Sprintf("%s is not a Google Cloud router: its cloud is one this CLI does not know (%q)", r.Name, r.Cloud))
			default:
				others = append(others, fmt.Sprintf("%s is an AWS router: dormeto aws routers upgrade %s", r.Name, r.Name))
			}
		}
		if len(others) > 0 {
			return usagef("%s", strings.Join(others, "\n"))
		}
		all = google
	}
	rows, err := sel.Select(all, tagged)
	if err != nil {
		return usageError{err}
	}
	// A Google Cloud router named that the manager does not upgrade: its sentence, and nothing starts.
	if refused := fleet.Refusals(rows, sel.Names); len(refused) > 0 {
		var lines []string
		for _, r := range refused {
			lines = append(lines, r.Router+": "+r.Reason)
		}
		return errors.New(strings.Join(lines, "\n"))
	}
	plan := fleet.PlanUpgrade(rows, routers.Available)
	info := textOut(c) // the plan and the progress; the result alone is on stdout with --json
	fmt.Fprint(info, plan.Text())
	result := func(r fleet.Result) error {
		if r.Skipped == nil {
			r.Skipped = []fleet.Skip{}
		}
		if o.asJSON {
			return output.JSON(c.OutOrStdout(), r)
		}
		return nil
	}
	if len(plan.Upgrade) == 0 || o.dryRun {
		return result(fleet.Result{Available: plan.Available, Upgraded: []fleet.Outcome{}, Skipped: plan.Skipped})
	}
	if !o.yes {
		if !deps.terminal(c.InOrStdin()) {
			return usagef("confirmation needed: pass --yes to upgrade without a terminal")
		}
		n := len(plan.Upgrade)
		question := fmt.Sprintf("Upgrade %d %s to %s?", n, fleet.Plural(n, "router"), plan.Available)
		ok, err := deps.confirm(ctx, c.InOrStdin(), info, question)
		if err != nil {
			return err
		}
		if !ok {
			fmt.Fprintln(info, "not confirmed: nothing started")
			return result(fleet.Result{Available: plan.Available, Upgraded: []fleet.Outcome{}, Skipped: plan.Skipped})
		}
	}
	followed, cancel := deps.timeout(ctx, o.timeout)
	defer cancel()
	res := fleet.Upgrade(followed, fleet.NewOperations(api), plan, fleet.UpgradeOptions{
		Concurrency: o.concurrency, Poll: followEvery, Sleep: deps.sleep, Now: deps.now,
		Progress: func(e fleet.Event) {
			if e.Ended {
				fmt.Fprintln(info, e.Line())
			} else {
				fmt.Fprintf(info, "… %s upgrading (operation %s)\n", e.Router, e.Operation)
			}
		},
	})
	if err := result(res); err != nil {
		return err
	}
	summary := res.Summary()
	if res.Stopped {
		cause := fmt.Errorf("timeout of %s reached: %s", o.timeout, summary)
		if ctx.Err() != nil { // a signal or the caller's end, not --timeout
			cause = fmt.Errorf("interrupted: %s", summary)
		}
		fmt.Fprintln(c.ErrOrStderr(), cause)
		if res.Unfinished() > 0 {
			fmt.Fprintln(c.ErrOrStderr(), unfinishedHint)
		}
		return exitCode(1)
	}
	if res.Failed() > 0 {
		if res.Unfinished() > 0 { // the summary first, then the hint, as on the other paths
			fmt.Fprintln(c.ErrOrStderr(), summary)
			fmt.Fprintln(c.ErrOrStderr(), unfinishedHint)
			return exitCode(1)
		}
		return errors.New(summary)
	}
	fmt.Fprintln(info, summary)
	return nil
}

// sleepFor waits d, or ends with the context's error as soon as it is done.
func sleepFor(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// promptConfirm asks question on a terminal and gives the answer, or the context's error as soon as it is done (a
// terminal's read does not end with Ctrl-C).
func promptConfirm(ctx context.Context, in io.Reader, out io.Writer, question string) (bool, error) {
	return install.Prompted(ctx, out, func() (bool, error) { return install.NewPrompter(in, out, true).Confirm(question) })
}
