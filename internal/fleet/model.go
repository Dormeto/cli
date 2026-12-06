package fleet

import "encoding/json"

// Router is a row of GET /iam/routers: what the CLI reads of it. The row as the API sent it is kept, so --json prints
// every field, not only these.
type Router struct {
	Name           string         `json:"name"`
	Cloud          string         `json:"cloud,omitempty"`   // aws or gcp; absent from a manager before Google Cloud's
	Account        string         `json:"account,omitempty"` // the AWS account, or the Google Cloud project; absent for a router of the manager's own account written in Terraform
	Region         string         `json:"region"`
	Source         string         `json:"source"`            // manager or terraform
	Version        string         `json:"version,omitempty"` // "" when unknown (null)
	Health         Health         `json:"health"`
	Workloads      int            `json:"workloads"`
	WorkloadStates map[string]int `json:"workloadStates,omitempty"`
	Error          string         `json:"error,omitempty"` // the router did not answer
	Operation      *OpRef         `json:"operation,omitempty"`
	Upgrade        *RouterUpgrade `json:"upgrade,omitempty"` // a Google Cloud router's; absent when the router did not answer, or from a manager before it

	raw json.RawMessage
}

// RouterUpgrade is the manager's verdict on upgrading a Google Cloud router itself: possible, to a version; or not, with
// the reason (no-release, up-to-date, too-old, own-image, upgrade-not-granted, access-change) and, but for up-to-date,
// the sentence that ends with the CLI command that upgrades it.
type RouterUpgrade struct {
	Possible bool   `json:"possible"`
	To       string `json:"to,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Text     string `json:"text,omitempty"`
}

// Health is a router's health as the manager reports it ("" when unknown).
type Health struct {
	Status string `json:"status"`
}

// OpRef is the install, upgrade or uninstall running on a router.
type OpRef struct {
	ID   string `json:"id"`
	Type string `json:"type"`
}

type routerFields Router // without the methods below, so that decoding does not recurse

func (r *Router) UnmarshalJSON(data []byte) error {
	var f routerFields
	if err := json.Unmarshal(data, &f); err != nil {
		return err
	}
	*r = Router(f)
	r.raw = append(json.RawMessage(nil), data...)
	return nil
}

// MarshalJSON is the row as the API sent it, or the fields known when it was built here.
func (r Router) MarshalJSON() ([]byte, error) {
	if r.raw != nil {
		return r.raw, nil
	}
	return json.Marshal(routerFields(r))
}

// Routers is the answer of GET /iam/routers: the rows and the version available ("" when the manager names none).
type Routers struct {
	Rows      []Router
	Available string
}

func (rs *Routers) UnmarshalJSON(data []byte) error {
	var a struct {
		Routers   []Router `json:"routers"`
		Available *struct {
			Version string `json:"version"`
		} `json:"available"`
	}
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	rs.Rows, rs.Available = a.Routers, ""
	if a.Available != nil {
		rs.Available = a.Available.Version
	}
	return nil
}

// MarshalJSON is the API's shape: available is absent when none is named.
func (rs Routers) MarshalJSON() ([]byte, error) {
	rows := rs.Rows
	if rows == nil {
		rows = []Router{}
	}
	a := struct {
		Routers   []Router `json:"routers"`
		Available *struct {
			Version string `json:"version"`
		} `json:"available,omitempty"`
	}{Routers: rows}
	if rs.Available != "" {
		a.Available = &struct {
			Version string `json:"version"`
		}{rs.Available}
	}
	return json.Marshal(a)
}

// Workload is a row of GET /iam/workloads. StateAt is when its state began; UpdatedAt the last change of any kind.
type Workload struct {
	WorkloadID string            `json:"workloadId"`
	Name       string            `json:"name,omitempty"`
	Router     string            `json:"router"`
	Cloud      string            `json:"cloud,omitempty"`
	Account    string            `json:"account,omitempty"`
	Region     string            `json:"region,omitempty"`
	State      string            `json:"state"`
	Tags       map[string]string `json:"tags,omitempty"`
	StateAt    string            `json:"stateAt,omitempty"`
	UpdatedAt  string            `json:"updatedAt,omitempty"`
	Scheduled  bool              `json:"scheduled,omitempty"` // a schedule is set (manager 0.16.0)
	// Kind is "standalone" for a standalone workload (its resource ResourceArn); absent for an HTTP one.
	Kind            string `json:"kind,omitempty"`
	ResourceArn     string `json:"resourceArn,omitempty"`
	ResourceMissing bool   `json:"resourceMissing,omitempty"`
}

// KindStandalone is a standalone workload's or candidate's kind; an HTTP one has none (KindOf says http).
const KindStandalone = "standalone"

// KindOf is the KIND column's word: standalone, else http (an HTTP row has no kind).
func KindOf(kind string) string {
	if kind == "" {
		return "http"
	}
	return kind
}

// RouterError is a router that did not answer the workloads' listing.
type RouterError struct {
	Router  string `json:"router"`
	Message string `json:"message"`
}

// Workloads is the answer of GET /iam/workloads.
type Workloads struct {
	Rows    []Workload      `json:"workloads"`
	Total   int             `json:"total"`
	ByState map[string]int  `json:"byState,omitempty"`
	Cursor  json.RawMessage `json:"cursor,omitempty"` // null when the listing is complete
	Errors  []RouterError   `json:"errors,omitempty"`
}

// More tells whether the answer is a page of a longer listing.
func (w Workloads) More() bool {
	c := string(w.Cursor)
	return c != "" && c != "null"
}
