package main

// `dormeto gcp check`, `install`, `status`, `uninstall`, `workloads` (gcp_workloads.go) and `connect` and `disconnect`
// (gcp_connect.go): the flags read into a gcponboard.Request and the run called with the
// real dependencies — the tokens of gcloud (its active configuration, or --gcloud-configuration), HTTPS with a 30 s
// timeout, the terminal's prompts when stdin is one, the user's cache directory ($XDG_CACHE_HOME, else ~/.cache) and
// the CLI's version. Exit codes: 0; 1 when a command lacks a permission or Google refuses; 2 for a bad flag or a missing
// answer; 128 and the signal's number when stopped.

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Dormeto/cli/internal/gcp"
	"github.com/Dormeto/cli/internal/gcp/access"
	"github.com/Dormeto/cli/internal/gcponboard"
	"github.com/Dormeto/cli/internal/install"
)

// gcpRun is one of internal/gcponboard's commands.
type gcpRun func(ctx context.Context, d gcponboard.Deps, r gcponboard.Request) int

// gcpRuns are the runs of the gcp commands: internal/gcponboard's, or a test's.
type gcpRuns struct {
	whoami, check, install, status, uninstall, routerSettings gcpRun
	routerPause, routerResume                                 gcpRun
	workloads                                                 gcpWorkloadRuns
	routerPage                                                gcpPageRuns
	connect, disconnect                                       gcpConnectRun
}

// theGcpRuns are internal/gcponboard's.
var theGcpRuns = gcpRuns{whoami: gcponboard.RunWhoami, check: gcponboard.RunCheck, install: gcponboard.Install, status: gcponboard.RunStatus, uninstall: gcponboard.Uninstall, routerSettings: gcponboard.RouterSettings, routerPause: gcponboard.RouterPause, routerResume: gcponboard.RouterResume, workloads: theGcpWorkloadRuns,
	routerPage: gcpPageRuns{gcponboard.RouterPageShow, gcponboard.RouterPageSet, gcponboard.RouterPageClear},
	connect:    gcponboard.Connect, disconnect: gcponboard.Disconnect}

// newGcp is the gcp commands; connect, disconnect and routers upgrade reach the manager with the fleet commands' dependencies.
func newGcp(runs gcpRuns, fleet fleetDeps, version string) *cobra.Command {
	cmd := &cobra.Command{Use: "gcp", Short: "Dormeto in Google Cloud: the routers and the workloads' onboarding", Args: noArgs, SilenceErrors: true,
		Long: "Dormeto in Google Cloud: the caller (whoami, check), the routers (install, uninstall, show, settings, pause, waiting page), the workloads'\n" +
			"onboarding and schedules, and the manager's connection to a project. The manager's own commands (routers list, workloads list,\n" +
			"savings, users...) serve AWS and Google Cloud and live under `dormeto aws`.\n\n" + regionRule}
	refuseUnknownSubcommands(cmd)
	defer refuseUnknownWords(cmd)
	cmd.AddCommand(newGcpCheck(runs.check, version), newGcpWhoami(runs.whoami, version), newGcpWorkloads(runs.workloads, version), newGcpSchedule(runs.workloads, version), newGcpRouters(runs, fleet, version),
		newGcpConnect(runs.connect, fleet, version), newGcpDisconnect(runs.disconnect, fleet, version))
	return cmd
}

// regionRule is §4.1's rule of --region, said in both subtrees' help: the manager's --region is where its API is
// (the manager's region), a router's is where the router runs.
const regionRule = "--region: on the manager's commands it is the manager's own region; on a router's commands\n" +
	"(dormeto gcp routers, dormeto gcp workloads) it is the router's, a Google Cloud region such as europe-west1."

// gcpFlags are the flags of the gcp commands.
type gcpFlags struct {
	project, region, image, version, configuration string
	json, yes, dryRun, force, accessOnly           bool
	with                                           []string
	ipLists                                        []string
	noIPLists                                      bool
	customPages                                    bool
	deleteRoles                                    bool // routers uninstall's --delete-roles
}

// gcpCommand is a gcp command calling run with the flags' request; a bad flag, an argument or a missing required flag
// exit 2.
func gcpCommand(use, short, long string, f *gcpFlags, required []string, version string, run gcpRun) *cobra.Command {
	cmd := &cobra.Command{
		Use: use, Short: short, Long: long, Args: noArgs, SilenceErrors: true,
		RunE: func(c *cobra.Command, _ []string) error {
			var lists []gcponboard.IPList
			for _, s := range f.ipLists {
				l, err := gcponboard.ParseIPList(s)
				if err != nil {
					fmt.Fprintln(c.ErrOrStderr(), err)
					return exitCode(2)
				}
				lists = append(lists, l)
			}
			if err := gcponboard.CheckIPLists(lists, f.noIPLists); err != nil {
				fmt.Fprintln(c.ErrOrStderr(), err)
				return exitCode(2)
			}
			ctx, signalled, stop := interruptible(c.Context())
			defer stop()
			r := gcponboard.Request{
				Project: f.project, Region: f.region, Image: f.image, Version: f.version, AccessOnly: f.accessOnly, Configuration: f.configuration, JSON: f.json, Yes: f.yes, DryRun: f.dryRun, Force: f.force, With: f.with,
				IPLists: lists, NoIPLists: f.noIPLists, DeleteRoles: f.deleteRoles}
			// Omitted, the switch is the install record's: only a given --custom-pages, =false included, sets it.
			if c.Flags().Changed("custom-pages") {
				on := f.customPages
				r.CustomPages = &on
			}
			code := run(ctx, gcpDeps(c, f.configuration, version), r)
			if s := signalled(); s != nil {
				code = signalCode(s)
			}
			if code != 0 {
				return exitCode(code)
			}
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.project, "project", "", "the Google Cloud project's ID (required)")
	fl.StringVar(&f.configuration, "gcloud-configuration", "", "the gcloud configuration to use (default: the active one)")
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		fmt.Fprintln(c.ErrOrStderr(), err)
		return exitCode(2)
	})
	cmd.PreRunE = func(c *cobra.Command, _ []string) error {
		for _, name := range required {
			if v, _ := c.Flags().GetString(name); v == "" {
				fmt.Fprintf(c.ErrOrStderr(), "--%s is required\n", name)
				return exitCode(2)
			}
		}
		return nil
	}
	return cmd
}

func newGcpCheck(run gcpRun, version string) *cobra.Command {
	var f gcpFlags
	cmd := gcpCommand("check", "Check which permissions you lack for each dormeto gcp command (read-only)",
		"Check, read-only, the permissions you hold in a Google Cloud project against what each dormeto gcp command\n"+
			"needs, which of Dormeto's APIs are on, and that a billing account is linked. Nothing is changed. Exit 1 when\n"+
			"a command lacks a permission or the project has no billing. connect and disconnect are tested for what they do in\n"+
			"a project; the bindings they change on folders and organizations are tested there by the commands themselves.\n\n"+
			"The permissions on the router's image (install-router's step image) and the API artifactregistry.googleapis.com\n"+
			"are tested only for a router of --image, a router image of your own: give --image before a first install with\n"+
			"it; with --region, the install record's image of --image is tested too. Dormeto's public image needs neither.\n"+
			"The onboard and offboard lists are the whole of what --request-logs needs, the backend services' updates and the\n"+
			"operations' reads included; an onboarding without it needs only the backend services' reads, and an offboarding\n"+
			"needs none of them unless the workload's onboarding turned its request logs on.",
		&f, []string{"project"}, version, run)
	cmd.Flags().StringVar(&f.region, "region", "", "the router's region")
	cmd.Flags().StringVar(&f.image, "image", "", "a router image of your own: also test its permissions and Artifact Registry's API, needed only for a router of --image")
	cmd.Flags().BoolVar(&f.json, "json", false, "print the report as JSON")
	withFlag(cmd, &f, "also test the permissions and APIs of these optional features (those of the install record are tested too with --region)")
	return cmd
}

func newGcpWhoami(run gcpRun, version string) *cobra.Command {
	var f gcpFlags
	cmd := gcpCommand("whoami", "Show the Google account you act as and the project it reaches (read-only)",
		"Show, read-only, the Google account the calls are made as, the gcloud configuration (the one given, or\n"+
			"(active)), and the project: its ID, its number and its parent (an organization, a folder, or none). A project\n"+
			"the account cannot see prints `Project <id> is not visible to <account>: no role in it` and exits 1. It needs no\n"+
			"permission beyond the ones `check` tests first.",
		&f, []string{"project"}, version, run)
	cmd.Flags().BoolVar(&f.json, "json", false, "print {account, configuration, project: {id, number, parent}}")
	return cmd
}

// withFlag is --with of check, install and uninstall: the optional access, comma-separated or repeated.
func withFlag(cmd *cobra.Command, f *gcpFlags, usage string) {
	cmd.Flags().StringSliceVar(&f.with, "with", nil, usage+": "+strings.Join(access.FeatureNames(), ", "))
}

func newGcpInstall(run gcpRun, version string) *cobra.Command {
	var f gcpFlags
	cmd := gcpCommand("install", "Install a Dormeto router and its access in a Google Cloud project and region",
		"Install a Dormeto router dmtr-<region> and what it needs in a Google Cloud project: the APIs, the custom roles\n"+
			"dormetoRouter and dormetoRouterBackends, the service account dmtr-<region>, its grants, the secure tag\n"+
			"dormeto=managed, the Firestore database dmtr-<region> with the install record, the Cloud Tasks queue\n"+
			"dmtr-<region>; then the router: the Cloud Run services dmtr-<region>-controller and dmtr-<region>-waker, the\n"+
			"controller's invoker binding, the waker's network endpoint group and the check job dmtr-<region>-check. It\n"+
			"checks your permissions first and changes nothing when one is missing, prints the plan (every IAM binding it\n"+
			"adds), asks before applying (--yes without a terminal), prints every IAM change after the steps that make one,\n"+
			"Dormeto's and Google's, and records them. Then it checks that both services are ready and that the controller\n"+
			"answers the router's version. Run again, it plans only what differs. It never changes or removes a binding it did\n"+
			"not add.\n\n"+
			"The router runs Dormeto's public image <multi-region>-docker.pkg.dev/dormeto-releases/router/router:<version>, in\n"+
			"the multi-region of --region (europe, us or asia), read without a token and deployed by its digest, which the plan\n"+
			"shows. Its default version is the one this CLI's access describes, "+gcponboard.DefaultRouterVersion()+": a first install takes it, and a\n"+
			"run upgrades an older router of Dormeto's to it. On a newer router, it stops before any change: upgrade the CLI.\n"+
			"--version installs another version, up to the default. --image installs a router image of your own instead, whose\n"+
			"tag is its version (a copy inside a VPC Service Controls perimeter, say): only that needs Artifact Registry's API\n"+
			"in the project and your permissions on the image, an image in another project needs Artifact Registry Reader\n"+
			"for this project's Cloud Run service agent (yours to give), and a later run keeps it, saying which public version\n"+
			"is available. --image and --version are exclusive. --access-only installs the access without the router: the record\n"+
			"says so, and later runs keep it until one with --version or --image (an older CLI's install without --image is\n"+
			"read as such). A new image changes the two services only.\n\n"+
			"With --with cloud-sql,gke it also installs the optional access of those features: their APIs, their custom\n"+
			"roles (dormetoRouterDatabasesRead and dormetoRouterDatabases; dormetoRouterKubernetes) and the router's grants,\n"+
			"kept in the install record. Without it, neither API is turned on (Google then adds service agents of its own). A\n"+
			"later run with more features adds them; a run without --with keeps the record's; only uninstall removes them.\n\n"+
			"With --with upgrades the router may update its own two Cloud Run services to a newer release of Dormeto's image\n"+
			"when the manager asks: the custom role dormetoRouterUpgrade (run.services.get, run.services.update), granted to\n"+
			"the router's service account on its controller and on its waker only, not on the project, with no API to turn\n"+
			"on. Off by default: without it the router cannot change its own code, and this command upgrades it. It needs\n"+
			"Dormeto's image (not --image, which stops the run) and a router that has the upgrade action; the record has it\n"+
			"once both services hold the grant. With --access-only nothing of it is installed. `dormeto gcp routers show`\n"+
			"says whether upgrades from the manager are allowed, and why not. `dormeto gcp routers upgrade` is that other way to\n"+
			"upgrade a router, through the manager, when the router allows it; this command also changes the access.\n\n"+
			"With --ip-list name=<n>,url=<u>[,refresh_hours=<hours>] (repeatable) the router ignores the addresses of those\n"+
			"lists: it downloads each over http(s), every 24 hours unless refresh_hours (AWS's name; refresh in 0.11.0) says\n"+
			"otherwise, and an address on one never wakes a workload by a visit (only the action ignore exists on Google Cloud;\n"+
			"an API client's explicit POST /_dormeto/wake still wakes). The lists go in DMT_IP_LISTS on both Cloud Run services\n"+
			"and in the install record, so the URL is printed in the plan, and one with credentials is refused. The set is\n"+
			"replaced by each run with --ip-list, cleared by --no-ip-lists, and kept by a run with neither (a later --version or\n"+
			"--image included). Either flag changes the two services, so it needs the router: it is refused with --access-only,\n"+
			"and on a router below 0.35.0, which does not read the lists. The waker runs at 512 MiB with a list, else 256 MiB.\n\n"+
			"With --custom-pages the router serves custom waiting pages, your HTML on the application's address (waiting-page\n"+
			"set --html): anyone who can invoke the controller sets a page, so they are off unless an administrator's install\n"+
			"turns them on. It sets DMT_CUSTOM_PAGES=1 on both Cloud Run services and customPages in the install record, which\n"+
			"the plan shows. --custom-pages=false turns them off: the router then refuses a custom page and serves none already\n"+
			"stored. A run without the flag keeps the record's. It changes the two services, so it needs the router: it is refused\n"+
			"with --access-only.",
		&f, []string{"project", "region"}, version, run)
	fl := cmd.Flags()
	fl.StringVar(&f.region, "region", "", "the router's region, such as europe-west1 (required)")
	fl.StringVar(&f.version, "version", "", "the router's version, from Dormeto's public image (default "+gcponboard.DefaultRouterVersion()+", the newest this CLI installs)")
	fl.StringVar(&f.image, "image", "", "a router image of your own, with its version as tag, instead of Dormeto's public image")
	fl.BoolVar(&f.accessOnly, "access-only", false, "install the access without the router (later runs keep it until one with --version or --image)")
	fl.BoolVar(&f.yes, "yes", false, yesAlways)
	fl.BoolVar(&f.dryRun, "dry-run", false, "print the plan and change nothing")
	planJSON(cmd, &f)
	fl.StringArrayVar(&f.ipLists, "ip-list", nil, "an IP list the router ignores: name=<n>,url=<http(s) URL>[,refresh_hours=<hours, default 24>], repeatable; replaces the set; needs the router")
	fl.BoolVar(&f.noIPLists, "no-ip-lists", false, "clear the router's IP lists")
	fl.BoolVar(&f.customPages, "custom-pages", false, "serve custom waiting pages, your HTML on the application's address (--custom-pages=false turns them off; a run without it keeps the record's); needs the router")
	withFlag(cmd, &f, "also install the optional access of these features (a later run adds more and a run without --with keeps the record's; only uninstall removes them)")
	return cmd
}

func newGcpStatus(run gcpRun, name, version string) *cobra.Command {
	var f gcpFlags
	cmd := gcpCommand(name, "Show a project's Dormeto routers: their install records and live states (read-only)",
		"Show, read-only, the Dormeto router of a project and region, or every router of the project without --region:\n"+
			"what its install record says (version, image, who installed it, the bindings Google added), and the live state of\n"+
			"its Cloud Run services, the controller's health, its network endpoint group, queue, job, database and grants. Exit 1\n"+
			"when something differs from the record or there is no router.",
		&f, []string{"project"}, version, run)
	cmd.Flags().StringVar(&f.region, "region", "", "the router's region (default: every router of the project)")
	cmd.Flags().BoolVar(&f.json, "json", false, "print the report as JSON")
	return cmd
}

func newGcpUninstall(run gcpRun, version string) *cobra.Command {
	var f gcpFlags
	cmd := gcpCommand("uninstall", "Remove what dormeto gcp routers install added for a router in a Google Cloud project and region",
		"Remove exactly what dormeto gcp routers install added for the router dmtr-<region>, from its install record: the check job,\n"+
			"the waker's network endpoint group, the Cloud Run services, the queue, the database with the record, the grants it\n"+
			"added to the project (never a binding that existed before it, nor someone else's member of a role), the secure tag,\n"+
			"and the service account. The custom roles dormetoRouter and dormetoRouterBackends (and a feature's) are left in place,\n"+
			"granting nothing once their grants are gone, and a later install updates and reuses them: Google keeps a deleted\n"+
			"role's ID for up to 44 days, in which an install could not create it again. --delete-roles deletes them with the\n"+
			"last router (an install then works within 7 days, undeleting them, or once Google frees the IDs). The roles and the\n"+
			"tag stay while another router's record in the project lists them. It checks your permissions first, refuses while workloads are\n"+
			"onboarded (--force offboards each one first, and checks the offboard permissions too), prints the plan, asks before\n"+
			"applying (--yes without a terminal) and removes in reverse order. It turns no API off and lists the APIs and the\n"+
			"bindings Google added as left in place. Run again after a stop, it continues.",
		&f, []string{"project", "region"}, version, run)
	fl := cmd.Flags()
	fl.StringVar(&f.region, "region", "", "the router's region, such as europe-west1 (required)")
	fl.BoolVar(&f.yes, "yes", false, yesAlways)
	fl.BoolVar(&f.dryRun, "dry-run", false, "print the plan and change nothing")
	planJSON(cmd, &f)
	fl.BoolVar(&f.force, "force", false, "offboard the onboarded workloads first")
	fl.BoolVar(&f.deleteRoles, "delete-roles", false, "delete the custom roles too, unless another router lists them (Google then blocks their IDs for up to 44 days)")
	withFlag(cmd, &f, "only validated and, with --force, tests these features' offboard permissions too: the uninstall always removes every feature the install record lists and tests theirs")
	return cmd
}

// planJSON is --json of routers install and uninstall: the released dry run's shape with the plan beside it.
func planJSON(cmd *cobra.Command, f *gcpFlags) {
	cmd.Flags().BoolVar(&f.json, "json", false, "print {targets, plan}: what it acts on and its plan, with dryRun true under --dry-run and confirmed false when declined (the words go to stderr)")
}

// gcpDeps are the real dependencies.
func gcpDeps(c *cobra.Command, configuration, version string) gcponboard.Deps {
	in, out := c.InOrStdin(), c.OutOrStdout()
	terminal := isTerminal(in)
	return gcponboard.Deps{
		Google:   &gcp.Client{HTTP: &http.Client{Timeout: 30 * time.Second}, Tokens: gcp.NewGcloud(configuration, nil)},
		Prompter: install.NewPrompter(in, textOut(c), terminal), // the questions on the words' stream: stderr under --json
		Terminal: terminal,
		Out:      out, Err: c.ErrOrStderr(),
		Now: time.Now,
		Sleep: func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		},
		Cache:   userCache(),
		Version: version,
	}
}

// userCache is $XDG_CACHE_HOME, else ~/.cache, on every OS (as the estimate's cache); "" when there is no home.
func userCache() string {
	if x := os.Getenv("XDG_CACHE_HOME"); x != "" {
		return x
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".cache")
}
