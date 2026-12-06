package gcponboard

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Dormeto/cli/internal/gcp/gcptest"
)

func (g *installRig) status(t *testing.T, r Request) (int, string) {
	t.Helper()
	g.out.Reset()
	code := RunStatus(context.Background(), g.d, r)
	return code, g.out.String()
}

var europeStatus = Request{Project: "dormeto-dev", Region: "europe-west1"}

func TestStatusText(t *testing.T) {
	g := routerInstalled(t)
	code, out := g.status(t, europeStatus)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	want := "Project dormeto-dev (1034397096264)\n" +
		"Router dmtr-europe-west1, region europe-west1: version 0.34.0, image " + routerImage + "\n" +
		"  installed 2026-10-29T10:00:00Z, updated 2026-10-29T10:00:00Z by me@example.com with the CLI 0.8.0\n" +
		"  custom pages: off\n" +
		"  upgrades: not allowed from the manager (dormeto gcp routers install --with upgrades allows them)\n" +
		"  ✓ service " + controllerName + ": ready, image " + routerImage + ", " + controllerURL + "\n" +
		"  ✓ service " + wakerName + ": ready, image " + routerImage + "\n" +
		"  ✓ health " + controllerURL + ": version 0.34.0\n" +
		"  ✓ network endpoint group " + wakerName + ": serverless, Cloud Run service " + wakerName + "\n" +
		"  ✓ queue dmtr-europe-west1: RUNNING\n" +
		"  ✓ job " + jobName + ": ENABLED, */5 * * * * Etc/UTC\n" +
		"  ✓ database dmtr-europe-west1: FIRESTORE_NATIVE, europe-west1\n" +
		"  ✓ grant projects/dormeto-dev/roles/dormetoRouter to " + routerMember + " on the project\n" +
		"  ✓ grant projects/dormeto-dev/roles/dormetoRouterBackends to " + routerMember + " on the project, if \"Dormeto-managed resources\": resource.matchTag('dormeto-dev/dormeto', 'managed')\n" +
		"  ✓ grant roles/datastore.user to " + routerMember + " on the project, if \"The router's database\": resource.name == \"projects/dormeto-dev/databases/dmtr-europe-west1\"\n" +
		"  ✓ grant roles/logging.viewAccessor to " + routerMember + " on the project, if \"The router's log view\": resource.name == \"" + logViewName + "\"\n" +
		"  ✓ grant roles/cloudtasks.enqueuer to " + routerMember + " on queue dmtr-europe-west1\n" +
		"  ✓ grant roles/iam.serviceAccountUser to " + routerMember + " on service account " + routerSA + "\n" +
		"  ✓ grant roles/run.invoker to " + routerMember + " on controller " + controllerName + "\n" +
		"  Google added: roles/run.serviceAgent to " + runAgent + " (after apis)\n" +
		"  Google added: roles/firestore.serviceAgent to " + firestoreAgent + " (after database)\n"
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestStatusChangesNothing(t *testing.T) {
	g := routerInstalled(t)
	before := len(g.s.Mutations())
	if code, out := g.status(t, europeStatus); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if after := len(g.s.Mutations()); after != before {
		t.Fatalf("%d mutating calls", after-before)
	}
}

func TestStatusJSON(t *testing.T) {
	g := routerInstalled(t)
	r := europeStatus
	r.JSON = true
	code, out := g.status(t, r)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	var rep StatusReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	if rep.Project.ID != "dormeto-dev" || rep.Project.Number != "1034397096264" || len(rep.Routers) != 1 {
		t.Fatalf("%+v", rep)
	}
	router := rep.Routers[0]
	if router.Router != "dmtr-europe-west1" || router.Region != "europe-west1" || !router.OK || router.Version != "0.34.0" ||
		router.Record == nil || router.Record.Image != routerImage || router.Record.RouterVersion != "0.34.0" {
		t.Fatalf("%+v", router)
	}
	kinds := map[string]int{}
	for _, res := range router.Resources {
		kinds[res.Kind]++
		if !res.OK {
			t.Errorf("%+v", res)
		}
	}
	if kinds["service"] != 2 || kinds["health"] != 1 || kinds["neg"] != 1 || kinds["queue"] != 1 || kinds["job"] != 1 || kinds["database"] != 1 {
		t.Errorf("%+v", router.Resources)
	}
	if router.Resources[0] != (ResourceStatus{Kind: "service", Name: controllerName, OK: true, State: "ready", Detail: "image " + routerImage + ", " + controllerURL}) {
		t.Errorf("%+v", router.Resources[0])
	}
	if len(router.Grants) != 7 {
		t.Fatalf("%+v", router.Grants)
	}
	for _, g := range router.Grants {
		if !g.Present {
			t.Errorf("%+v", g)
		}
	}
	// The JSON's own words.
	var raw struct {
		Routers []struct {
			Grants []map[string]any `json:"grants"`
		} `json:"routers"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatal(err)
	}
	if first := raw.Routers[0].Grants[0]; first["role"] == nil || first["member"] == nil || first["on"] != "project" || first["present"] != true {
		t.Fatalf("%+v", first)
	}
}

func TestStatusOfTheAccessAlone(t *testing.T) {
	g := newInstallRig(t)
	if code, out := g.run(t, europe); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	code, out := g.status(t, europeStatus)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "Router dmtr-europe-west1, region europe-west1: the access only, no image\n", "  ✓ queue dmtr-europe-west1: RUNNING\n")
	for _, not := range []string{"service dmtr", "health", "network endpoint group", "job"} {
		if strings.Contains(out, not) {
			t.Errorf("%q in:\n%s", not, out)
		}
	}
}

func TestStatusSaysWhatIsWrongAndExits1(t *testing.T) {
	g := routerInstalled(t)
	g.s.Lock()
	g.s.RunServices["europe-west1/"+wakerName].TerminalCondition = gcptest.RunCondition{Type: "Ready", State: "CONDITION_FAILED", Message: "the revision crashed"}
	g.s.RunServices["europe-west1/"+controllerName].Template.Containers[0].Image = nextImage
	g.s.HealthVersion = "0.33.0"
	delete(g.s.NEGs, "europe-west1/"+wakerName)
	g.s.Jobs["europe-west1/"+jobName].State = "PAUSED"
	delete(g.s.Policies, "projects/dormeto-dev/locations/europe-west1/queues/dmtr-europe-west1")
	g.s.Unlock()
	code, out := g.status(t, europeStatus)
	if code != 1 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out,
		"  ✗ service "+controllerName+": ready, image "+nextImage+", "+controllerURL+": not the recorded image\n",
		"  ✗ service "+wakerName+": not ready (the revision crashed), image "+routerImage+"\n",
		"  ✗ health "+controllerURL+": version 0.33.0, not the recorded 0.34.0\n",
		"  ✗ network endpoint group "+wakerName+": missing\n",
		"  ✗ job "+jobName+": PAUSED, */5 * * * * Etc/UTC\n",
		"  ✗ grant roles/cloudtasks.enqueuer to "+routerMember+" on queue dmtr-europe-west1\n",
		"  ✓ grant roles/run.invoker to ")
}

func TestStatusSaysWhatItCouldNotRead(t *testing.T) {
	g := routerInstalled(t)
	refuse := func(host, path string) {
		g.s.Refuse(gcptest.Refusal{Host: host, Path: path, Code: 403, Status: "PERMISSION_DENIED", Message: "denied"})
	}
	refuse("cloudscheduler.googleapis.com", "/v1/projects/dormeto-dev/locations/europe-west1/jobs/"+jobName)
	refuse("cloudtasks.googleapis.com", "/v2/projects/dormeto-dev/locations/europe-west1/queues/dmtr-europe-west1:getIamPolicy")
	code, out := g.status(t, europeStatus)
	if code != 1 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  ✗ job "+jobName+": unreadable: google: 403 PERMISSION_DENIED: denied\n",
		"  ✗ grant roles/cloudtasks.enqueuer to "+routerMember+" on queue dmtr-europe-west1: google: 403 PERMISSION_DENIED: denied\n")
}

func TestStatusOfARecordThatCannotBeRead(t *testing.T) {
	g := routerInstalled(t)
	g.s.Lock()
	g.s.Documents[recordDB+"/install/record"] = map[string]any{"data": map[string]any{"stringValue": "not JSON"}}
	g.s.Unlock()
	code, out := g.status(t, europeStatus)
	if code != 1 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "not installed (no install record)\n", "  ✗ record install/record: unreadable: ")
}

func TestStatusOfARegionWithoutARouter(t *testing.T) {
	g := newInstallRig(t)
	code, out := g.status(t, europeStatus)
	if code != 1 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "Router dmtr-europe-west1, region europe-west1: not installed (no install record)\n", "  ✗ database dmtr-europe-west1: missing (its API is off)\n")
	if strings.Contains(out, "service dmtr") {
		t.Fatal(out)
	}
}

func TestStatusWithoutARegionFindsTheRouters(t *testing.T) {
	g := routerInstalled(t)
	west4 := Request{Project: "dormeto-dev", Region: "europe-west4", Yes: true, AccessOnly: true}
	if code, out := g.run(t, west4); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	g.s.Lock()
	g.s.Databases["(default)"] = &gcptest.Database{Type: "FIRESTORE_NATIVE", LocationID: "europe-west1"}
	g.s.Unlock()
	code, out := g.status(t, Request{Project: "dormeto-dev"})
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "Router dmtr-europe-west1, region europe-west1: version 0.34.0", "Router dmtr-europe-west4, region europe-west4: the access only, no image\n")
	if strings.Contains(out, "(default)") {
		t.Fatal(out)
	}
}

func TestStatusWithoutARouterInTheProject(t *testing.T) {
	g := newInstallRig(t)
	code, out := g.status(t, Request{Project: "dormeto-dev"})
	if code != 1 || out != "Project dormeto-dev (1034397096264)\nNo Dormeto router in project dormeto-dev.\n" {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	r := Request{Project: "dormeto-dev", JSON: true}
	code, out = g.status(t, r)
	if code != 1 || compacted(out) != `{"project":{"id":"dormeto-dev","number":"1034397096264","parent":""},"routers":[]}` || !indentedAsAWS(out) {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

func TestStatusOfAProjectNotVisibleOrABadRegion(t *testing.T) {
	g := newInstallRig(t)
	g.s.NoRole = true
	code, out := g.status(t, europeStatus)
	if code != 1 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "Project dormeto-dev is not visible to me@example.com: no role in it\n")

	code, out = g.status(t, Request{Project: "dormeto-dev", Region: "europe"})
	if code != 2 || !strings.Contains(out, "--region") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

// A stopped run's drift is visible: the lists on both services are compared with the record's, and printed.
func TestStatusComparesTheIPListsOnBothServicesWithTheRecord(t *testing.T) {
	g := listsRouter(t)
	if code, out := g.run(t, withLists(plain, blockList)); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	code, out := g.status(t, europeStatus)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  IP list scanners: "+blockList.URL+", every 24 hours, action ignore\n")
	for _, name := range []string{controllerName, wakerName} {
		svc := g.s.RunServices["europe-west1/"+name]
		env := svc.Template.Containers[0].Env
		kept := slices.DeleteFunc(slices.Clone(env), func(e gcptest.RunEnv) bool { return e.Name == "DMT_IP_LISTS" })
		svc.Template.Containers[0].Env = kept
		code, out := g.status(t, europeStatus)
		if code != 1 {
			t.Fatalf("%s: exit %d:\n%s", name, code, out)
		}
		contains(t, out, "  ✗ service "+name+": ready, image "+nextImage)
		contains(t, out, "DMT_IP_LISTS is not set, not the recorded IP lists\n")
		svc.Template.Containers[0].Env = env
		if code, out := g.status(t, europeStatus); code != 0 {
			t.Fatalf("%s: exit %d:\n%s", name, code, out)
		}
	}
}

// The custom pages switch is shown from the record and compared on both services: a turn-off stopped between them leaves the
// waker serving the stored HTML, and status must say so.
func TestStatusShowsTheCustomPagesSwitchAndComparesItOnBothServicesWithTheRecord(t *testing.T) {
	g := newRouterRig(t)
	if code, out := g.run(t, withCustomPages(withImage, true)); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	code, out := g.status(t, europeStatus)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  custom pages: on\n")
	for _, name := range []string{controllerName, wakerName} {
		svc := g.s.RunServices["europe-west1/"+name]
		env := svc.Template.Containers[0].Env
		svc.Template.Containers[0].Env = slices.DeleteFunc(slices.Clone(env), func(e gcptest.RunEnv) bool { return e.Name == "DMT_CUSTOM_PAGES" })
		code, out := g.status(t, europeStatus)
		if code != 1 {
			t.Fatalf("%s: exit %d:\n%s", name, code, out)
		}
		contains(t, out, "  ✗ service "+name+": ready, image ", "DMT_CUSTOM_PAGES is not set, but the record has custom pages on\n")
		svc.Template.Containers[0].Env = env
		if code, out := g.status(t, europeStatus); code != 0 {
			t.Fatalf("%s: exit %d:\n%s", name, code, out)
		}
	}
	// The record off, a service still on: the stopped turn-off.
	if code, out := g.run(t, withCustomPages(plain, false)); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	code, out = g.status(t, europeStatus)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  custom pages: off\n")
	svc := g.s.RunServices["europe-west1/"+wakerName]
	svc.Template.Containers[0].Env = append(svc.Template.Containers[0].Env, gcptest.RunEnv{Name: "DMT_CUSTOM_PAGES", Value: "1"})
	code, out = g.status(t, europeStatus)
	if code != 1 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "DMT_CUSTOM_PAGES is 1, but the record has custom pages off\n")
}

// Lists on a service the record does not list are drift too.
func TestStatusSaysListsTheRecordDoesNotHave(t *testing.T) {
	g := listsRouter(t)
	svc := g.s.RunServices["europe-west1/"+wakerName]
	svc.Template.Containers[0].Env = append(svc.Template.Containers[0].Env, gcptest.RunEnv{Name: "DMT_IP_LISTS", Value: blockListEnv})
	code, out := g.status(t, europeStatus)
	if code != 1 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "DMT_IP_LISTS is "+blockListEnv+", not the recorded IP lists\n")
}

func TestStatusPrintsTheRecordedKubernetesAccess(t *testing.T) {
	g := newRbacRig(t)
	if code, out := g.call(t, WorkloadsAccessGrant, shopAccess); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	code, out := g.status(t, europeStatus)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "  Kubernetes access: Role and RoleBinding dormeto-shop, namespace shop, cluster europe-west1-b/shop-cluster\n")
}

// A router of Dormeto's public image runs it by digest: that is the recorded image, and another digest is not.
func TestStatusOfARouterOfThePublicImageComparesItsDigest(t *testing.T) {
	def := embeddedRouterVersion()
	g := publicRig(t, def)
	if code, out := g.run(t, plain); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	code, out := g.status(t, europeStatus)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "Router dmtr-europe-west1, region europe-west1: version "+def+", image "+publicImage(def)+"\n",
		"  ✓ service "+controllerName+": ready, image "+deployedOf(def)+", "+controllerURL+"\n",
		"  ✓ service "+wakerName+": ready, image "+deployedOf(def)+"\n")
	g.s.Lock()
	if waker := g.s.RunServices["europe-west1/"+wakerName]; waker != nil {
		waker.Template.Containers[0].Image = "europe-docker.pkg.dev/dormeto-releases/router/router@sha256:other"
	}
	g.s.Unlock()
	code, out = g.status(t, europeStatus)
	if code != 1 || !strings.Contains(out, "  ✗ service "+wakerName+": ready, image europe-docker.pkg.dev/dormeto-releases/router/router@sha256:other: not the recorded image\n") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

// The manager's reporting line (the push design §4, §7): what the controller's health answers under `report`, in a router
// of 0.41.0 and above; a router below answers none and prints no line.
func TestStatusSaysWhereTheRouterReports(t *testing.T) {
	const host = "abc123.execute-api.eu-west-1.amazonaws.com"
	cases := []struct {
		name   string
		report any // the health's "report", absent when not set
		set    bool
		want   string // the line, "" for none
	}{
		{"a report sent", map[string]any{"host": host, "lastSentAt": "2026-11-14T09:55:00Z", "sentThrough": "j-42"}, true,
			"  manager: reports to " + host + ", last 2026-11-14T09:55:00Z\n"},
		{"nothing sent yet", map[string]any{"host": host, "lastSentAt": nil, "sentThrough": nil}, true,
			"  manager: reports to " + host + ", none sent yet\n"},
		{"a router the manager does not know", map[string]any{"host": host, "lastSentAt": nil, "sentThrough": nil, "lastRefusal": "router_unknown"}, true,
			"  manager: reports refused by " + host + ": the manager does not know this router (dormeto gcp connect)\n"},
		{"a failing report", map[string]any{"host": host, "lastSentAt": "2026-11-14T09:55:00Z", "sentThrough": "j-42", "lastError": "timeout"}, true,
			"  manager: reports to " + host + " failing: timeout, last sent 2026-11-14T09:55:00Z\n"},
		{"a failing report never sent", map[string]any{"host": host, "lastSentAt": nil, "sentThrough": nil, "lastError": "timeout"}, true,
			"  manager: reports to " + host + " failing: timeout, none sent yet\n"},
		{"told nowhere", nil, true,
			"  manager: not told where to report yet (no manager connected; after dormeto gcp connect or a new install, the manager tells it within about 5 minutes)\n"},
		{"a state not read", map[string]any{"error": "firestore timed out"}, true,
			"  manager: report state not read: firestore timed out\n"},
		{"an older router", nil, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := routerInstalled(t)
			if c.set {
				g.s.HealthFields = map[string]any{"report": c.report}
			}
			code, out := g.status(t, europeStatus)
			if code != 0 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			if c.want == "" {
				if strings.Contains(out, "manager:") || strings.Contains(out, "report") {
					t.Errorf("a line about reports in:\n%s", out)
				}
			} else {
				contains(t, out, c.want)
			}
			r := europeStatus
			r.JSON = true
			_, js := g.status(t, r)
			var raw struct {
				Routers []map[string]json.RawMessage `json:"routers"`
			}
			if err := json.Unmarshal([]byte(js), &raw); err != nil {
				t.Fatal(err)
			}
			got, present := raw.Routers[0]["report"]
			if present != c.set {
				t.Fatalf("report present %v, want %v in:\n%s", present, c.set, js)
			}
			if c.set {
				want, _ := json.Marshal(c.report)
				var a, b any
				_ = json.Unmarshal(got, &a)
				_ = json.Unmarshal(want, &b)
				if !reflect.DeepEqual(a, b) {
					t.Errorf("report %s, want %s", got, want)
				}
			}
		})
	}
}
