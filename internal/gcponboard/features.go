package gcponboard

// The optional features (`--with cloud-sql,gke,upgrades`): each adds its APIs, custom roles and the router's grants to the
// base ones, through the same steps (a grant on the controller or the waker is the cloudRun step's). The install record holds the choice; a run with fewer features than the record keeps the
// record's (only the uninstall removes a feature). A feature granted on the router's two services (upgrades) comes with
// the router: the access alone installs nothing of it, an image of the customer's own refuses it, and it joins the record
// only once the cloudRun step has bound its grants on both services, since the router reads the record's features.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"

	"github.com/Dormeto/cli/internal/gcp"
	"github.com/Dormeto/cli/internal/gcp/access"
)

// featureSet is the names, sorted and without duplicates.
func featureSet(names ...[]string) []string {
	var out []string
	for _, l := range names {
		out = append(out, l...)
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// useFeatures sets the run's features: the request's and the record's. It follows loadRecord. The APIs on are read when
// the record holds a feature --with does not name, or APIs an earlier run asked for and was stopped before seeing them on
// (they are recorded as this install's, whatever feature asked), and those of the record's features that are off are
// turned on again. A feature joins the record only once its APIs are on (the apis step, or none to turn on): one Google
// refuses must not block the runs after it. One granted on the services waits for the cloudRun step (x.awaiting).
func (x *run) useFeatures() error {
	x.features = featureSet(x.rec.Features, x.r.With)
	x.recordedFeatures = slices.Clone(x.rec.Features)
	var recorded []string
	for _, name := range x.rec.Features {
		if !slices.Contains(x.r.With, name) {
			recorded = append(recorded, name)
		}
	}
	if (len(recorded) > 0 || len(x.rec.Enabling) > 0) && x.number != "" {
		on, err := enabledServices(x.ctx, x.d.Google, x.number)
		if err != nil {
			return err
		}
		for _, api := range everyAPI() {
			if slices.Contains(on, api) && !slices.Contains(x.enabled, api) {
				x.enabled = append(x.enabled, api)
			}
		}
		for _, name := range recorded {
			for _, api := range access.Load().Features[name].APIs {
				if !slices.Contains(on, api) && !slices.Contains(x.turningOn, api) {
					x.turningOn = append(x.turningOn, api)
				}
			}
		}
	}
	for _, name := range featureSet(x.r.With) {
		if slices.Contains(x.rec.Features, name) {
			continue
		}
		if onServices(name) {
			x.awaiting = append(x.awaiting, name)
			continue
		}
		if slices.ContainsFunc(access.Load().Features[name].APIs, func(api string) bool { return slices.Contains(x.turningOn, api) }) {
			x.joining = append(x.joining, name)
			continue
		}
		x.rec.Features = featureSet(x.rec.Features, []string{name})
		x.recChanged = true
	}
	return nil
}

// onServices tells whether a feature has a grant on the router's controller or waker: it then needs the router.
func onServices(feature string) bool {
	return slices.ContainsFunc(access.Load().Features[feature].Router, func(g access.Grant) bool { return g.On == "controller" || g.On == "waker" })
}

// useServiceFeatures follows useRouter, which says what the run installs, for the features granted on the router's two
// services. With the access alone, those asked for are left out of the run, which says so. With an image of the customer's
// own, asked for or recorded, the run stops before any change: the router refuses to upgrade such an image (own-image), so
// the feature's role and grants would be there for nothing.
func (x *run) useServiceFeatures() error {
	var onRouter []string
	for _, name := range x.features {
		if onServices(name) {
			onRouter = append(onRouter, name)
		}
	}
	if len(onRouter) == 0 {
		return nil
	}
	def := embeddedRouterVersion()
	if x.image == "" {
		for _, name := range x.awaiting {
			x.notice("the feature %s comes with the router, which the access alone does not install: nothing of it is installed. Give --with %s when you install the router (dormeto gcp routers install --version %s --with %s)",
				name, name, def, name)
			x.features = slices.DeleteFunc(x.features, func(f string) bool { return f == name })
		}
		x.awaiting = nil
		return nil
	}
	if x.digest != "" {
		return nil
	}
	for _, name := range onRouter {
		if slices.Contains(x.awaiting, name) {
			return &stop{2, fmt.Sprintf("--with %s: upgrades from the manager need Dormeto's image, and router %s runs an image of your own (%s), which the router refuses to upgrade. Run again without --with %s, or install Dormeto's image: dormeto gcp routers install --version %s --with %s.\nNothing was changed.",
				name, x.n.router, x.image, name, def, name)}
		}
	}
	name := onRouter[0]
	if x.keepsRouter {
		return &stop{2, fmt.Sprintf("router %s has the feature %s, which needs Dormeto's image, and runs an image of your own (%s): the router refuses to upgrade itself, and the feature's role and grants are left unused. Install Dormeto's image (dormeto gcp routers install --version %s), or uninstall the router (dormeto gcp routers uninstall) and install it again without the feature.\nNothing was changed.",
			x.n.router, name, x.image, def)}
	}
	return &stop{2, fmt.Sprintf("--image: router %s has the feature %s, which needs Dormeto's image: with an image of your own (%s) the router refuses to upgrade itself, and the feature's role and grants would be left unused. Keep Dormeto's image (run without --image), or uninstall the router (dormeto gcp routers uninstall) and install it again with --image.\nNothing was changed.",
		x.n.router, name, x.image)}
}

// joinServiceFeatures records the features granted on the two services, once both hold their grants: the cloudRun step
// has bound them, or its plan found them all there.
func (x *run) joinServiceFeatures() {
	if len(x.awaiting) == 0 {
		return
	}
	x.rec.Features = featureSet(x.rec.Features, x.awaiting)
	x.awaiting, x.recChanged = nil, true
}

// everyAPI are the APIs of the manifest, the features' too.
func everyAPI() []string {
	out := slices.Clone(access.Load().APIs)
	for _, name := range access.FeatureNames() {
		out = append(out, access.Load().Features[name].APIs...)
	}
	return out
}

// apisWith are the manifest's APIs and those of the named features; Artifact Registry's for an image of the customer's own
// only.
func apisWith(features []string, ownImage bool) []string {
	out := slices.Clone(access.Load().APIs)
	if !ownImage {
		out = slices.DeleteFunc(out, func(api string) bool { return api == imageAPI })
	}
	for _, name := range featureSet(features) {
		out = append(out, access.Load().Features[name].APIs...)
	}
	return out
}

// roleDef is a custom role of the manifest or of one of its features.
func roleDef(id string) access.Role {
	if r, ok := access.Load().Roles[id]; ok {
		return r
	}
	for _, f := range access.Load().Features {
		if r, ok := f.Roles[id]; ok {
			return r
		}
	}
	return access.Role{}
}

// roleIDsWith are the manifest's custom roles and those of the named features, sorted.
func roleIDsWith(features []string) []string {
	var ids []string
	for id := range access.Load().Roles {
		ids = append(ids, id)
	}
	for _, name := range features {
		for id := range access.Load().Features[name].Roles {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// allRoleIDs are the custom roles of the manifest and of every feature: the uninstall removes those the record lists.
func allRoleIDs() []string { return roleIDsWith(access.FeatureNames()) }

// roleIDs are the custom roles of this run: the base ones and those of its features.
func (x *run) roleIDs() []string { return roleIDsWith(x.features) }

// recordedFeatures are the features of the router's install record in the database (recordInDatabase).
func recordedFeatures(x *run) ([]string, error) {
	rec, err := recordInDatabase(x)
	return rec.Features, err
}

// recordInDatabase is the router's install record in the database: none when the region has no record (no database, or
// its API off); any other failure to read it is an error, as a feature not tested must not pass for tested.
func recordInDatabase(x *run) (Record, error) {
	var doc recordDocument
	// Not through get: an API that is off is no reason to wait for it, a report only tests.
	switch err := x.d.Google.Do(x.ctx, http.MethodGet, x.recordURL(), nil, &doc); {
	case err == nil:
	case gcp.IsNotFound(err), serviceDisabled(err):
		return Record{}, nil
	default:
		return Record{}, err
	}
	var rec Record
	if err := json.Unmarshal([]byte(doc.Fields.Data.StringValue), &rec); err != nil {
		return Record{}, fmt.Errorf("%s in database %s: %w", recordPath, x.n.database, err)
	}
	return rec, nil
}
