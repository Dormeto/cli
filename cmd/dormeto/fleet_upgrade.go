package main

// `dormeto aws routers upgrade` and `dormeto gcp routers upgrade`, one run: the plan (routers upgraded, routers skipped and
// why), the confirmation, then one upgrade-router operation per router started in the manager and followed until it ends.
// Exit codes: 0 (also when the confirmation is declined: nothing started); 1 when an upgrade failed or did not start, the
// manager refused, a Google Cloud router named is one the manager does not upgrade, or --timeout stopped the following; 2 for a bad flag or argument, or no --yes without a terminal; 128 and the
// signal's number on a signal.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/Dormeto/cli/internal/fleet"
	"github.com/Dormeto/cli/internal/install"
	"github.com/Dormeto/cli/internal/output"
)

// unfinishedHint is printed when upgrades are started whose end the run did not see.
const unfinishedHint = "the started upgrades go on in the manager: follow them in its Operations view"

// followEvery is how often an operation is read while it runs.
const followEvery = 5 * time.Second

// upgradeLong is the help both upgrade commands share: `dormeto aws routers upgrade` and `dormeto gcp routers upgrade` are
// one run on the manager's routers, of both clouds.
const upgradeLong = "Upgrade the routers named, narrowed by the filters (--all takes neither: every router of the manager, AWS's and\n" +
	"Google Cloud's). A router written in Terraform, up to date, newer than the version available, of unknown version or busy\n" +
	"with an operation is skipped, and the reason printed. A Google Cloud router is upgraded when the manager says it can be\n" +
	"(installed --with upgrades, on Dormeto's image, with the access the release needs); otherwise it is skipped with the\n" +
	"manager's sentence, which ends with the command that upgrades it, and named, it stops the run with that sentence before\n" +
	"anything starts (exit 1). The plan is printed, then confirmed on a terminal (--yes without one; --dry-run stops there).\n" +
	"The upgrades run in the manager, at most --concurrency at once; Ctrl-C or --timeout stops the following, not the\n" +
	"upgrades."

func newRoutersUpgrade(f *fleetFlags, deps fleetDeps) *cobra.Command {
	return routersUpgradeCommand(f, deps, upgradeLong, "region")
}

// newGcpRoutersUpgrade is `dormeto gcp routers upgrade`: `dormeto aws routers upgrade`'s run, the manager found as
// `dormeto gcp connect` finds it (--profile, --env, --api-url, and --manager-region for the fleet commands' --region,
// which dormeto gcp keeps for a Google Cloud region).
func newGcpRoutersUpgrade(deps fleetDeps) *cobra.Command {
	f := &fleetFlags{}
	cmd := routersUpgradeCommand(f, deps, upgradeLong+"\n\n"+
		"It is `dormeto aws routers upgrade`, with the same routers, plan and exit codes; the manager is found with --profile,\n"+
		"--env, --manager-region and --api-url. The other way to upgrade a Google Cloud router is `dormeto gcp routers install`,\n"+
		"which needs no manager and also changes the router's access.", "manager-region")
	cmd.SilenceUsage = true
	fl := cmd.Flags()
	fl.StringVar(&f.profile, "profile", "", "the AWS profile that reaches the manager (default: the SDK's)")
	fl.StringVar(&f.region, "manager-region", "", "the manager's AWS region (default: the profile's); --region is a Google Cloud region in dormeto gcp")
	bindManager(fl, &f.env, &f.apiURL)
	account := fl.Lookup("account") // as aliasProject gives the manager's commands under aws
	fl.AddFlag(&pflag.Flag{Name: "project", Usage: "an alias of --account: a Google Cloud project", Value: account.Value, DefValue: account.DefValue})
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		fmt.Fprintln(c.ErrOrStderr(), err)
		return exitCode(2)
	})
	return cmd
}

// routersUpgradeCommand is the upgrade of the manager's routers, under aws or gcp: managerRegion is the name of the flag
// that says the manager's region there.
func routersUpgradeCommand(f *fleetFlags, deps fleetDeps, long, managerRegion string) *cobra.Command {
	var (
		filters          = routerFilters{managerRegion: managerRegion}
		all, dryRun, yes bool
		asJSON           bool
		concurrency      int
		timeout          time.Duration
	)
	cmd := &cobra.Command{
		Use: "upgrade [<router>...]", Short: "Upgrade routers to the version available",
		Long:          long,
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
				return runUpgrade(ctx, c, deps, api, sel, filters.tags, upgradeFlags{dryRun, yes, asJSON, concurrency, timeout})
			})
		},
	}
	filters.bind(cmd)
	fl := cmd.Flags()
	fl.BoolVar(&all, "all", false, "every router of the manager (takes no names nor filters)")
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
	rows, err := sel.Select(routers.Rows, tagged)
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
