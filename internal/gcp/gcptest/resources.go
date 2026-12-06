package gcptest

// The resources of `dormeto gcp routers install`: custom roles, service accounts, tags, Firestore, Cloud Tasks, their policies
// and the long-running operations. Every handler here runs under the server's lock.

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Role is a custom role.
type Role struct {
	Title, Description, Stage string
	Permissions               []string
	Deleted                   bool
}

// ServiceAccount is a service account.
type ServiceAccount struct {
	DisplayName, Description string
	Disabled                 bool
}

// Tag is a tag key or a tag value.
type Tag struct {
	Name, Parent, ShortName, Description, NamespacedName string
	// Bound makes the tag a value bound to a resource: deleting it is refused (FAILED_PRECONDITION). BoundLate has the
	// deletion accepted and its operation fail for the same reason.
	Bound, BoundLate bool
}

// Database is a Firestore database.
type Database struct {
	Type, LocationID, DeleteProtectionState, PointInTimeRecoveryEnablement string
}

// Queue is a Cloud Tasks queue's settings.
type Queue struct {
	MaxAttempts             int
	MinBackoff, MaxBackoff  string
	MaxDispatchesPerSecond  float64
	MaxConcurrentDispatches int
}

// Refusal makes the fake answer an error before any handler, Times times (0: always), to the calls of Method (any when
// empty) to Host whose path starts with Path. Reason, when set, is the error's google.rpc.ErrorInfo reason.
type Refusal struct {
	Method, Host, Path string
	Times              int
	Code               int
	Status, Message    string
	Reason             string
}

// Refuse adds a refusal.
func (s *Server) Refuse(r Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusals = append(s.refusals, &r)
}

// refusal is the refusal of the call, if any; it counts it. Under the lock.
func (s *Server) refusal(r *http.Request) *Refusal {
	for _, f := range s.refusals {
		if f.Times < 0 || (f.Method != "" && f.Method != r.Method) || f.Host != r.Host || !strings.HasPrefix(r.URL.Path, f.Path) {
			continue
		}
		if f.Times > 0 {
			if f.Times--; f.Times == 0 {
				f.Times = -1
			}
		}
		return f
	}
	return nil
}

// Field is the string value of a field of a Firestore document ("" when there is none).
func (s *Server) Field(database, path, field string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, _ := s.Documents[database+"/"+path][field].(map[string]any)
	str, _ := v["stringValue"].(string)
	return str
}

func failWith(w http.ResponseWriter, code int, status, message, reason string, metadata map[string]string) {
	e := map[string]any{"code": code, "status": status, "message": message}
	if reason != "" {
		e["details"] = []any{map[string]any{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": reason,
			"domain": "googleapis.com", "metadata": metadata}}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{"error": e})
}

func noRoute(w http.ResponseWriter, r *http.Request) {
	Fail(w, 404, "NOT_FOUND", "gcptest: no route for "+r.Method+" "+r.Host+r.URL.Path)
}

// disabled answers SERVICE_DISABLED when api is not enabled, or still propagating.
func (s *Server) disabled(w http.ResponseWriter, api string) bool {
	if slices.Contains(s.Enabled, api) {
		if s.Propagating[api] <= 0 {
			return false
		}
		s.Propagating[api]--
	}
	failWith(w, 403, "PERMISSION_DENIED", fmt.Sprintf("%s has not been used in project %s before or it is disabled.", api, s.ProjectNumber),
		"SERVICE_DISABLED", map[string]string{"service": api, "consumer": "projects/" + s.ProjectNumber})
	return true
}

func (s *Server) next() string {
	s.serial++
	return strconv.Itoa(s.serial)
}

// operation is a long-running operation: done after polls more polls, its effect then applied once.
type operation struct {
	polls    int
	done     bool
	effect   func()
	response any
	// code and message are its error, once done (code 0: it succeeds), its gRPC code as Google's operations answer it.
	code    int
	message string
}

// operate starts an operation named name and answers it: done at once when OperationPolls is 0.
func (s *Server) operate(w http.ResponseWriter, name string, response any, effect func()) {
	s.start(w, name, &operation{polls: s.OperationPolls, effect: effect, response: response})
}

// operateFailing starts an operation that ends with an error, its effect applied all the same.
func (s *Server) operateFailing(w http.ResponseWriter, name string, code int, message string, effect func()) {
	s.start(w, name, &operation{polls: s.OperationPolls, effect: effect, code: code, message: message})
}

func (s *Server) start(w http.ResponseWriter, name string, op *operation) {
	s.ops[name] = op
	if op.polls <= 0 {
		s.finish(op)
	}
	Reply(w, s.operationBody(name, op))
}

func (s *Server) finish(op *operation) {
	if !op.done {
		op.done = true
		if op.effect != nil {
			op.effect()
		}
	}
}

func (s *Server) operationBody(name string, op *operation) map[string]any {
	out := map[string]any{"name": name, "done": op.done}
	if op.done && op.response != nil {
		out["response"] = op.response
	}
	if op.done && op.code != 0 {
		out["error"] = map[string]any{"code": op.code, "message": op.message}
	}
	return out
}

// FinishOperations finishes every operation still running, as Google does whether anyone polls it or not (a CLI that
// stopped waiting).
func (s *Server) FinishOperations() {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := make([]string, 0, len(s.ops))
	for name := range s.ops {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		s.finish(s.ops[name])
	}
}

// Poll answers a poll of an operation as Google does, for a test's Route that handles only some of them.
func (s *Server) Poll(w http.ResponseWriter, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.poll(w, name)
}

func (s *Server) poll(w http.ResponseWriter, name string) {
	op, ok := s.ops[name]
	if !ok {
		Fail(w, 404, "NOT_FOUND", "operation "+name+" not found")
		return
	}
	if op.polls--; op.polls <= 0 {
		s.finish(op)
	}
	Reply(w, s.operationBody(name, op))
}

// batchEnable enables services; turning run.googleapis.com on grants Cloud Run's service agent its role on the project,
// and compute.googleapis.com, with DefaultEditor, Editor to the default service account.
func (s *Server) batchEnable(w http.ResponseWriter, number string, body []byte) {
	var in struct {
		ServiceIDs []string `json:"serviceIds"`
	}
	if s.NoRole || number != s.ProjectNumber {
		Fail(w, 403, "PERMISSION_DENIED", "The caller does not have permission")
		return
	}
	if json.Unmarshal(body, &in) != nil || len(in.ServiceIDs) == 0 || len(in.ServiceIDs) > 20 {
		Fail(w, 400, "INVALID_ARGUMENT", "between 1 and 20 services")
		return
	}
	s.operate(w, "operations/acf."+s.next(), nil, func() {
		for _, api := range in.ServiceIDs {
			if slices.Contains(s.Enabled, api) {
				continue
			}
			s.Enabled = append(s.Enabled, api)
			if api == "run.googleapis.com" {
				s.Policy = addBinding(s.Policy, "roles/run.serviceAgent",
					"serviceAccount:service-"+s.ProjectNumber+"@serverless-robot-prod.iam.gserviceaccount.com")
			}
			if g, ok := s.GrantOnEnable[api]; ok {
				s.Policy = addBinding(s.Policy, g[0], g[1])
			}
			if api == "compute.googleapis.com" && s.DefaultEditor {
				s.Policy = addBinding(s.Policy, "roles/editor", "serviceAccount:"+s.ProjectNumber+"-compute@developer.gserviceaccount.com")
			}
		}
	})
}

// generic is v as decoded JSON (maps and slices of any).
func generic(v any) map[string]any {
	b, _ := json.Marshal(v)
	var out map[string]any
	json.Unmarshal(b, &out)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

// addBinding gives member role (no condition) in policy, and changes its etag.
func addBinding(policy map[string]any, role, member string) map[string]any {
	p := generic(policy)
	bindings, _ := p["bindings"].([]any)
	found := false
	for _, b := range bindings {
		m, _ := b.(map[string]any)
		if m["role"] != role || m["condition"] != nil {
			continue
		}
		members, _ := m["members"].([]any)
		if !slices.Contains(members, any(member)) {
			m["members"] = append(members, member)
		}
		found = true
		break
	}
	if !found {
		bindings = append(bindings, map[string]any{"role": role, "members": []any{member}})
	}
	p["bindings"] = bindings
	etag, _ := p["etag"].(string)
	p["etag"] = etag + "x"
	return p
}

// lagging refuses a policy naming a service account created here that IAM does not know yet.
func (s *Server) lagging(w http.ResponseWriter, policy map[string]any) bool {
	var p struct {
		Bindings []struct {
			Members []string `json:"members"`
		} `json:"bindings"`
	}
	b, _ := json.Marshal(policy)
	json.Unmarshal(b, &p)
	for _, binding := range p.Bindings {
		for _, m := range binding.Members {
			email, ok := strings.CutPrefix(m, "serviceAccount:")
			if ok && s.lag[email] > 0 {
				s.lag[email]--
				Fail(w, 400, "INVALID_ARGUMENT", "Service account "+email+" does not exist.")
				return true
			}
		}
	}
	return false
}

// unknownRole refuses a policy that binds a custom role of the project that does not exist or is deleted, as Google does
// (400, "Role … is not supported for this resource."). A role of another project or of an organization is not checked.
func (s *Server) unknownRole(w http.ResponseWriter, policy map[string]any) bool {
	var p struct {
		Bindings []struct {
			Role string `json:"role"`
		} `json:"bindings"`
	}
	b, _ := json.Marshal(policy)
	json.Unmarshal(b, &p)
	for _, binding := range p.Bindings {
		id, ok := strings.CutPrefix(binding.Role, "projects/"+s.ProjectID+"/roles/")
		if role := s.Roles[id]; ok && (role == nil || role.Deleted) {
			Fail(w, 400, "INVALID_ARGUMENT", "Role "+binding.Role+" is not supported for this resource.")
			return true
		}
	}
	return false
}

// resourcePolicy answers getIamPolicy and setIamPolicy of a resource of Policies.
func (s *Server) resourcePolicy(w http.ResponseWriter, name, verb string, body []byte) {
	switch verb {
	case "getIamPolicy":
		p, ok := s.Policies[name]
		if !ok {
			p = map[string]any{"version": 1, "etag": "ACAB"}
		}
		Reply(w, p)
	case "setIamPolicy":
		var in struct {
			Policy map[string]any `json:"policy"`
		}
		if json.Unmarshal(body, &in) != nil || in.Policy == nil {
			Fail(w, 400, "INVALID_ARGUMENT", "no policy")
			return
		}
		if s.lagging(w, in.Policy) || s.unknownRole(w, in.Policy) {
			return
		}
		etag, _ := in.Policy["etag"].(string)
		in.Policy["etag"] = etag + "x"
		s.Policies[name] = in.Policy
		Reply(w, in.Policy)
	default:
		Fail(w, 404, "NOT_FOUND", "no method "+verb)
	}
}

// maxRoleDescription is the longest description of a custom role Google takes: 256 characters ("Role", IAM's REST reference).
const maxRoleDescription = 256

// longDescription refuses a role's description longer than Google takes, as Google does (400).
func longDescription(w http.ResponseWriter, description string) bool {
	if len(description) <= maxRoleDescription {
		return false
	}
	Fail(w, 400, "INVALID_ARGUMENT", fmt.Sprintf("The description of the role is %d characters long, more than %d.", len(description), maxRoleDescription))
	return true
}

func (s *Server) roleBody(id string, role *Role) map[string]any {
	return roleBodyIn("projects/"+s.ProjectID, id, role)
}

func roleBodyIn(parent, id string, role *Role) map[string]any {
	out := map[string]any{"name": parent + "/roles/" + id, "title": role.Title, "description": role.Description,
		"includedPermissions": role.Permissions, "stage": role.Stage, "etag": "BwR" + id}
	if role.Deleted {
		out["deleted"] = true
	}
	return out
}

func (s *Server) accountBody(email string, a *ServiceAccount) map[string]any {
	return map[string]any{"name": "projects/" + s.ProjectID + "/serviceAccounts/" + email, "projectId": s.ProjectID,
		"email": email, "uniqueId": "1" + strconv.Itoa(len(email)), "displayName": a.DisplayName, "description": a.Description,
		"disabled": a.Disabled}
}

// iam serves custom roles (a project's and an organization's), service accounts and their policies, and the workload
// identity pools (connection.go), under the project's ID or number.
func (s *Server) iam(w http.ResponseWriter, r *http.Request, body []byte) {
	roles, parent := s.Roles, "projects/"+s.ProjectID
	rest, ok := strings.CutPrefix(r.URL.Path, "/v1/projects/"+s.ProjectID+"/")
	if !ok {
		rest, ok = strings.CutPrefix(r.URL.Path, "/v1/projects/"+s.ProjectNumber+"/")
	}
	if org, tail, found := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/organizations/"), "/"); !ok && found && strings.HasPrefix(r.URL.Path, "/v1/organizations/") && s.Scopes["organizations/"+org] {
		roles, parent, rest, ok = s.orgRoles(org), "organizations/"+org, tail, true
		defer s.keepOrgRoles(org, roles)
	}
	if other, tail, found := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/projects/"), "/"); !ok && found && s.OtherProjects[other] != nil && strings.HasPrefix(tail, "roles") {
		roles, parent, rest, ok = s.otherRoles(other), "projects/"+other, tail, true
		defer s.keepOtherRoles(other, roles)
	}
	if !ok {
		Fail(w, 403, "PERMISSION_DENIED", "The caller does not have permission")
		return
	}
	if parent == "projects/"+s.ProjectID && s.disabled(w, "iam.googleapis.com") {
		return
	}
	if pools, found := strings.CutPrefix(rest, "locations/global/workloadIdentityPools"); found {
		s.pools(w, r, pools, body)
		return
	}
	kind, item, _ := strings.Cut(rest, "/")
	item, verb, _ := strings.Cut(item, ":")
	switch {
	case kind == "roles" && item == "" && r.Method == http.MethodPost:
		var in struct {
			RoleID string `json:"roleId"`
			Role   struct {
				Title               string   `json:"title"`
				Description         string   `json:"description"`
				IncludedPermissions []string `json:"includedPermissions"`
				Stage               string   `json:"stage"`
			} `json:"role"`
		}
		if json.Unmarshal(body, &in) != nil || in.RoleID == "" {
			Fail(w, 400, "INVALID_ARGUMENT", "no roleId")
			return
		}
		if _, ok := roles[in.RoleID]; ok {
			Fail(w, 409, "ALREADY_EXISTS", "A role named "+in.RoleID+" in this "+strings.TrimSuffix(strings.Split(parent, "/")[0], "s")+" already exists.")
			return
		}
		if longDescription(w, in.Role.Description) {
			return
		}
		role := &Role{Title: in.Role.Title, Description: in.Role.Description, Permissions: in.Role.IncludedPermissions, Stage: in.Role.Stage}
		roles[in.RoleID] = role
		Reply(w, roleBodyIn(parent, in.RoleID, role))
	case kind == "roles" && item != "":
		role, ok := roles[item]
		if !ok {
			Fail(w, 404, "NOT_FOUND", "The role named "+parent+"/roles/"+item+" was not found.")
			return
		}
		switch {
		case verb == "" && r.Method == http.MethodGet:
		case verb == "" && r.Method == http.MethodDelete:
			// A role is deleted softly: it is answered with deleted set, and can be undeleted.
			role.Deleted = true
		case verb == "undelete" && r.Method == http.MethodPost:
			if !role.Deleted {
				Fail(w, 400, "FAILED_PRECONDITION", "The role is not deleted.")
				return
			}
			role.Deleted = false
		case verb == "" && r.Method == http.MethodPatch:
			if role.Deleted {
				Fail(w, 400, "FAILED_PRECONDITION", "You can't update a deleted role.")
				return
			}
			var in struct {
				Title               string   `json:"title"`
				Description         string   `json:"description"`
				IncludedPermissions []string `json:"includedPermissions"`
				Stage               string   `json:"stage"`
			}
			json.Unmarshal(body, &in)
			if longDescription(w, in.Description) {
				return
			}
			for _, field := range strings.Split(r.URL.Query().Get("updateMask"), ",") {
				switch field {
				case "title":
					role.Title = in.Title
				case "description":
					role.Description = in.Description
				case "includedPermissions":
					role.Permissions = in.IncludedPermissions
				case "stage":
					role.Stage = in.Stage
				}
			}
		default:
			noRoute(w, r)
			return
		}
		Reply(w, roleBodyIn(parent, item, role))
	case kind == "serviceAccounts" && item == "" && r.Method == http.MethodPost:
		var in struct {
			AccountID      string `json:"accountId"`
			ServiceAccount struct {
				DisplayName string `json:"displayName"`
				Description string `json:"description"`
			} `json:"serviceAccount"`
		}
		if json.Unmarshal(body, &in) != nil || in.AccountID == "" {
			Fail(w, 400, "INVALID_ARGUMENT", "no accountId")
			return
		}
		email := in.AccountID + "@" + s.ProjectID + ".iam.gserviceaccount.com"
		if _, ok := s.ServiceAccounts[email]; ok {
			Fail(w, 409, "ALREADY_EXISTS", "Service account "+in.AccountID+" already exists within project projects/"+s.ProjectID+".")
			return
		}
		a := &ServiceAccount{DisplayName: in.ServiceAccount.DisplayName, Description: in.ServiceAccount.Description}
		s.ServiceAccounts[email] = a
		s.lag[email] = s.AccountLag
		s.readLag[email] = s.ReadLag
		Reply(w, s.accountBody(email, a))
	case kind == "serviceAccounts" && item != "":
		a, ok := s.ServiceAccounts[item]
		if !ok {
			Fail(w, 404, "NOT_FOUND", "Unknown service account")
			return
		}
		if verb == "" && r.Method == http.MethodGet && s.readLag[item] > 0 {
			s.readLag[item]--
			Fail(w, 404, "NOT_FOUND", "Unknown service account")
			return
		}
		switch {
		case verb == "" && r.Method == http.MethodGet:
			Reply(w, s.accountBody(item, a))
		case verb == "" && r.Method == http.MethodDelete:
			delete(s.ServiceAccounts, item)
			delete(s.Policies, "projects/"+s.ProjectID+"/serviceAccounts/"+item)
			Reply(w, map[string]any{})
		case verb == "getIamPolicy" && r.Method == http.MethodPost && len(strings.TrimSpace(string(body))) > 0:
			// IAM's service accounts take the version in the query: "The request body must be empty."
			Fail(w, 400, "INVALID_ARGUMENT", `Invalid JSON payload received. Unknown name "options": Cannot find field.`)
		case (verb == "getIamPolicy" || verb == "setIamPolicy") && r.Method == http.MethodPost:
			s.resourcePolicy(w, "projects/"+s.ProjectID+"/serviceAccounts/"+item, verb, body)
		default:
			noRoute(w, r)
		}
	default:
		noRoute(w, r)
	}
}

// orgRoles are an organization's custom roles, by ID, from OrgRoles; keepOrgRoles writes them back.
func (s *Server) orgRoles(org string) map[string]*Role {
	out := map[string]*Role{}
	for key, role := range s.OrgRoles {
		if n, id, _ := strings.Cut(key, "/"); n == org {
			out[id] = role
		}
	}
	return out
}

func (s *Server) keepOrgRoles(org string, roles map[string]*Role) {
	for id, role := range roles {
		s.OrgRoles[org+"/"+id] = role
	}
}

// otherRoles are another project's custom roles, by ID, from OtherRoles; keepOtherRoles writes them back.
func (s *Server) otherRoles(project string) map[string]*Role {
	out := map[string]*Role{}
	for key, role := range s.OtherRoles {
		if p, id, _ := strings.Cut(key, "/"); p == project {
			out[id] = role
		}
	}
	return out
}

func (s *Server) keepOtherRoles(project string, roles map[string]*Role) {
	for id, role := range roles {
		s.OtherRoles[project+"/"+id] = role
	}
}

func tagBody(t *Tag) map[string]any {
	return map[string]any{"name": t.Name, "parent": t.Parent, "shortName": t.ShortName, "description": t.Description,
		"namespacedName": t.NamespacedName}
}

// tags serves tag keys and values: created by operations, read by namespaced name (403 when missing, as Google, and when the
// caller lacks resourcemanager.tagKeys.get or tagValues.get in the name's project, which Google answers alike).
func (s *Server) tags(w http.ResponseWriter, r *http.Request, body []byte) {
	if s.disabled(w, "cloudresourcemanager.googleapis.com") {
		return
	}
	values := strings.HasPrefix(r.URL.Path, "/v3/tagValues")
	store := s.TagKeys
	if values {
		store = s.TagValues
	}
	if name, verb, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v3/"), ":"); ok && values && r.Method == http.MethodPost {
		if _, found := store[name]; !found {
			Fail(w, 403, "PERMISSION_DENIED", "Permission denied on resource '"+name+"' (or it may not exist).")
			return
		}
		s.resourcePolicy(w, name, verb, body)
		return
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/namespaced") && r.Method == http.MethodGet:
		name := r.URL.Query().Get("name")
		project, _, _ := strings.Cut(name, "/")
		get := "resourcemanager.tagKeys.get"
		if values {
			get = "resourcemanager.tagValues.get"
		}
		if !s.holds("projects/"+project, get) {
			Fail(w, 403, "PERMISSION_DENIED", "Permission denied on resource '"+name+"' (or it may not exist).")
			return
		}
		for _, t := range store {
			if t.NamespacedName == name {
				Reply(w, tagBody(t))
				return
			}
		}
		Fail(w, 403, "PERMISSION_DENIED", "Permission denied on resource '"+name+"' (or it may not exist).")
	case r.Method == http.MethodDelete:
		name := strings.TrimPrefix(r.URL.Path, "/v3/")
		t, ok := store[name]
		if !ok {
			Fail(w, 403, "PERMISSION_DENIED", "Permission denied on resource '"+name+"' (or it may not exist).")
			return
		}
		if t.Bound || (values && s.bound(name)) {
			Fail(w, 400, "FAILED_PRECONDITION", "The tag value "+name+" is still bound to resources.")
			return
		}
		if t.BoundLate {
			s.operateFailing(w, "operations/rctag."+s.next(), 9, "The tag value "+name+" is still bound to resources.", nil)
			return
		}
		if !values {
			for _, v := range s.TagValues {
				if v.Parent == name {
					Fail(w, 400, "FAILED_PRECONDITION", "The tag key "+name+" still has values.")
					return
				}
			}
		}
		s.operate(w, "operations/rctag."+s.next(), tagBody(t), func() { delete(store, name) })
	case (r.URL.Path == "/v3/tagKeys" || r.URL.Path == "/v3/tagValues") && r.Method == http.MethodPost:
		var in struct {
			Parent, ShortName, Description string
		}
		if json.Unmarshal(body, &in) != nil || in.ShortName == "" {
			Fail(w, 400, "INVALID_ARGUMENT", "no shortName")
			return
		}
		namespace := ""
		switch {
		case !values && in.Parent == "projects/"+s.ProjectNumber:
			namespace = s.ProjectID
		case values && s.TagKeys[in.Parent] != nil:
			namespace = s.TagKeys[in.Parent].NamespacedName
		default:
			Fail(w, 400, "INVALID_ARGUMENT", "unknown parent "+in.Parent)
			return
		}
		t := &Tag{Parent: in.Parent, ShortName: in.ShortName, Description: in.Description, NamespacedName: namespace + "/" + in.ShortName}
		for _, other := range store {
			if other.NamespacedName == t.NamespacedName {
				Fail(w, 409, "ALREADY_EXISTS", t.NamespacedName+" already exists")
				return
			}
		}
		if values {
			t.Name = "tagValues/" + s.next()
		} else {
			t.Name = "tagKeys/" + s.next()
		}
		s.operate(w, "operations/rctag."+s.next(), tagBody(t), func() { store[t.Name] = t })
	default:
		noRoute(w, r)
	}
}

func (s *Server) databaseBody(id string, d *Database) map[string]any {
	return map[string]any{"name": "projects/" + s.ProjectID + "/databases/" + id, "type": d.Type, "locationId": d.LocationID,
		"deleteProtectionState": d.DeleteProtectionState, "pointInTimeRecoveryEnablement": d.PointInTimeRecoveryEnablement}
}

// firestore serves databases (created by operations) and documents.
func (s *Server) firestore(w http.ResponseWriter, r *http.Request, body []byte) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/v1/projects/"+s.ProjectID+"/databases")
	if !ok {
		Fail(w, 403, "PERMISSION_DENIED", "The caller does not have permission")
		return
	}
	if s.disabled(w, "firestore.googleapis.com") {
		return
	}
	if rest == "" && r.Method == http.MethodPost {
		id := r.URL.Query().Get("databaseId")
		var in Database
		if json.Unmarshal(body, &in) != nil || id == "" {
			Fail(w, 400, "INVALID_ARGUMENT", "no databaseId")
			return
		}
		if _, ok := s.Databases[id]; ok {
			Fail(w, 409, "ALREADY_EXISTS", "Database already exists.")
			return
		}
		d := &in
		s.operate(w, "projects/"+s.ProjectID+"/databases/"+id+"/operations/"+s.next(), s.databaseBody(id, d), func() {
			s.Databases[id] = d
			// Google's side effect: Firestore's service agent and its role, at the first database.
			s.Policy = addBinding(s.Policy, "roles/firestore.serviceAgent",
				"serviceAccount:service-"+s.ProjectNumber+"@gcp-sa-firestore.iam.gserviceaccount.com")
		})
		return
	}
	if rest == "" && r.Method == http.MethodGet {
		ids := make([]string, 0, len(s.Databases))
		for id := range s.Databases {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		databases := []map[string]any{}
		for _, id := range ids {
			databases = append(databases, s.databaseBody(id, s.Databases[id]))
		}
		Reply(w, map[string]any{"databases": databases})
		return
	}
	id, tail, _ := strings.Cut(strings.TrimPrefix(rest, "/"), "/")
	if strings.HasPrefix(tail, "operations/") && r.Method == http.MethodGet {
		s.poll(w, "projects/"+s.ProjectID+"/databases/"+id+"/"+tail)
		return
	}
	d, ok := s.Databases[id]
	if !ok {
		Fail(w, 404, "NOT_FOUND", "The database "+id+" does not exist for project "+s.ProjectID)
		return
	}
	path, isDocument := strings.CutPrefix(tail, "documents/")
	switch {
	case tail == "" && r.Method == http.MethodGet:
		Reply(w, s.databaseBody(id, d))
	case tail == "" && r.Method == http.MethodDelete:
		name := "projects/" + s.ProjectID + "/databases/" + id + "/operations/" + s.next()
		gone := func() {
			delete(s.Databases, id)
			for key := range s.Documents {
				if strings.HasPrefix(key, id+"/") {
					delete(s.Documents, key)
				}
			}
		}
		if s.DatabaseOperationGone {
			gone()
			Reply(w, map[string]any{"name": name, "done": false}) // never registered: its poll is a 404
			return
		}
		s.operate(w, name, nil, gone)
	case isDocument && r.Method == http.MethodGet:
		fields, ok := s.Documents[id+"/"+path]
		if !ok {
			Fail(w, 404, "NOT_FOUND", "Document \"projects/"+s.ProjectID+"/databases/"+id+"/documents/"+path+"\" not found.")
			return
		}
		Reply(w, map[string]any{"name": "projects/" + s.ProjectID + "/databases/" + id + "/documents/" + path, "fields": fields, "updateTime": updateTime(fields)})
	case isDocument && r.Method == http.MethodPatch:
		var in struct {
			Fields map[string]any `json:"fields"`
		}
		if json.Unmarshal(body, &in) != nil {
			Fail(w, 400, "INVALID_ARGUMENT", "bad document")
			return
		}
		current, exists := s.Documents[id+"/"+path]
		query := r.URL.Query()
		switch time := query.Get("currentDocument.updateTime"); {
		case query.Get("currentDocument.exists") == "false" && exists:
			Fail(w, 409, "ALREADY_EXISTS", "Document already exists: "+path)
			return
		case (time != "" || query.Get("currentDocument.exists") == "true") && !exists:
			Fail(w, 404, "NOT_FOUND", "No document to update: "+path)
			return
		case time != "" && time != updateTime(current):
			Fail(w, 400, "FAILED_PRECONDITION", "the stored version ("+updateTime(current)+") does not match the required base version ("+time+")")
			return
		}
		s.Documents[id+"/"+path] = in.Fields
		Reply(w, map[string]any{"name": "projects/" + s.ProjectID + "/databases/" + id + "/documents/" + path, "fields": in.Fields, "updateTime": updateTime(in.Fields)})
	default:
		noRoute(w, r)
	}
}

// updateTime is a document's version, as Firestore writes it: it follows the fields, so a test that places a document by
// hand is a write too.
func updateTime(fields map[string]any) string {
	b, _ := json.Marshal(fields)
	h := fnv.New32a()
	h.Write(b)
	return fmt.Sprintf("2026-11-01T10:00:00.%06dZ", h.Sum32()%1000000)
}

func (s *Server) queueBody(region, id string, q *Queue) map[string]any {
	return map[string]any{
		"name":  "projects/" + s.ProjectID + "/locations/" + region + "/queues/" + id,
		"state": "RUNNING",
		"retryConfig": map[string]any{"maxAttempts": q.MaxAttempts, "minBackoff": q.MinBackoff, "maxBackoff": q.MaxBackoff,
			"maxDoublings": 16, "maxRetryDuration": "0s"},
		"rateLimits": map[string]any{"maxDispatchesPerSecond": q.MaxDispatchesPerSecond, "maxBurstSize": 100,
			"maxConcurrentDispatches": q.MaxConcurrentDispatches},
	}
}

type queueIn struct {
	Name        string `json:"name"`
	RetryConfig struct {
		MaxAttempts int    `json:"maxAttempts"`
		MinBackoff  string `json:"minBackoff"`
		MaxBackoff  string `json:"maxBackoff"`
	} `json:"retryConfig"`
	RateLimits struct {
		MaxDispatchesPerSecond  float64 `json:"maxDispatchesPerSecond"`
		MaxConcurrentDispatches int     `json:"maxConcurrentDispatches"`
	} `json:"rateLimits"`
}

// cloudTasks serves queues and their policies.
func (s *Server) cloudTasks(w http.ResponseWriter, r *http.Request, body []byte) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/v2/projects/"+s.ProjectID+"/locations/")
	if !ok {
		Fail(w, 403, "PERMISSION_DENIED", "The caller does not have permission")
		return
	}
	if s.disabled(w, "cloudtasks.googleapis.com") {
		return
	}
	region, tail, _ := strings.Cut(rest, "/")
	id, isQueue := strings.CutPrefix(tail, "queues/")
	id, verb, _ := strings.Cut(id, ":")
	switch {
	case tail == "queues" && r.Method == http.MethodPost:
		var in queueIn
		if json.Unmarshal(body, &in) != nil {
			Fail(w, 400, "INVALID_ARGUMENT", "bad queue")
			return
		}
		prefix := "projects/" + s.ProjectID + "/locations/" + region + "/queues/"
		qid, ok := strings.CutPrefix(in.Name, prefix)
		if !ok || qid == "" {
			Fail(w, 400, "INVALID_ARGUMENT", "bad queue name "+in.Name)
			return
		}
		if _, ok := s.Queues[region+"/"+qid]; ok {
			Fail(w, 409, "ALREADY_EXISTS", "Queue already exists")
			return
		}
		if s.BlockedQueues[region+"/"+qid] {
			Reply(w, map[string]any{"name": in.Name, "state": "RUNNING"})
			return
		}
		q := &Queue{MaxAttempts: in.RetryConfig.MaxAttempts, MinBackoff: in.RetryConfig.MinBackoff, MaxBackoff: in.RetryConfig.MaxBackoff,
			MaxDispatchesPerSecond: in.RateLimits.MaxDispatchesPerSecond, MaxConcurrentDispatches: in.RateLimits.MaxConcurrentDispatches}
		s.Queues[region+"/"+qid] = q
		Reply(w, s.queueBody(region, qid, q))
	case isQueue && id != "":
		q, ok := s.Queues[region+"/"+id]
		if !ok {
			Fail(w, 404, "NOT_FOUND", "Requested entity was not found.")
			return
		}
		switch {
		case verb == "" && r.Method == http.MethodGet:
		case verb == "" && r.Method == http.MethodDelete:
			delete(s.Queues, region+"/"+id)
			delete(s.Policies, "projects/"+s.ProjectID+"/locations/"+region+"/queues/"+id)
			Reply(w, map[string]any{})
			return
		case verb == "" && r.Method == http.MethodPatch:
			var in queueIn
			json.Unmarshal(body, &in)
			for _, field := range strings.Split(r.URL.Query().Get("updateMask"), ",") {
				switch field {
				case "retryConfig":
					q.MaxAttempts, q.MinBackoff, q.MaxBackoff = in.RetryConfig.MaxAttempts, in.RetryConfig.MinBackoff, in.RetryConfig.MaxBackoff
				case "rateLimits":
					q.MaxDispatchesPerSecond, q.MaxConcurrentDispatches = in.RateLimits.MaxDispatchesPerSecond, in.RateLimits.MaxConcurrentDispatches
				}
			}
		case (verb == "getIamPolicy" || verb == "setIamPolicy") && r.Method == http.MethodPost:
			s.resourcePolicy(w, "projects/"+s.ProjectID+"/locations/"+region+"/queues/"+id, verb, body)
			return
		default:
			noRoute(w, r)
			return
		}
		Reply(w, s.queueBody(region, id, q))
	default:
		noRoute(w, r)
	}
}
