package route

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

type pipelineDoc struct {
	Version int            `json:"version"`
	Steps   []pipelineStep `json:"steps"`
}

type pipelineClassifier struct {
	Provider string `json:"provider"`
	Region   string `json:"region,omitempty"`
	Model    string `json:"model"`
}

type pipelinePath struct {
	ID       string         `json:"id"`
	Label    string         `json:"label"`
	Keywords []string       `json:"keywords,omitempty"`
	Intent   string         `json:"intent,omitempty"`
	Fallback bool           `json:"fallback,omitempty"`
	Steps    []pipelineStep `json:"steps"`
}

type pipelineStep struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Provider  string `json:"provider,omitempty"`
	Region    string `json:"region,omitempty"`
	Model     string `json:"model,omitempty"`
	AccountID string `json:"account_id,omitempty"`
	// AccountIDs is the console's checked-account list. Parsing expands it
	// into one member seat per account so a saved document and a live compile
	// agree. The canonical document keeps AccountID only.
	AccountIDs    []string            `json:"account_ids,omitempty"`
	Weight        int                 `json:"weight,omitempty"`
	AggregationID string              `json:"aggregation_id,omitempty"`
	Classifier    *pipelineClassifier `json:"classifier,omitempty"`
	Paths         []pipelinePath      `json:"paths,omitempty"`
	Fallback      []pipelineStep      `json:"fallback,omitempty"`
	// SeatGroup tags every account expanded from one canvas seat card with the
	// same compile-time group number. Recomputed on every parse and never
	// serialized into the canonical document. Zero means ungrouped.
	SeatGroup int `json:"-"`
}

// CollectPipeline validates a document and returns the canonical JSON plus
// every concrete member any path can reach. Members are what the catalog and
// provider-policy check see.
func CollectPipeline(id, document string, catalog map[string]accounts.Aggregation) (string, []accounts.AggregationMember, error) {
	doc, err := parsePipeline(document)
	if err != nil {
		return "", nil, err
	}
	var seq int
	members, err := collectSteps(id, doc.Steps, 0, map[string]bool{id: true}, catalog, &seq)
	if err != nil {
		return "", nil, err
	}
	members, err = accounts.NormalizeAggregationMembers(members)
	if err != nil {
		return "", nil, err
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return "", nil, err
	}
	return string(raw), members, nil
}

// CompilePipeline selects one path and builds the seats for a single request.
// labels maps ClassifierTarget.Key to the label a classifier returned. An
// empty label falls through to keywords and then the fallback path.
// allowedGrants is the caller's API key grant list (nil/empty = no filter).
// Region-scoped entries are honored per member/seat via GrantsAllowed.
func CompilePipeline(agg accounts.Aggregation, catalog map[string]accounts.Aggregation, text string, labels map[string]string, allowedGrants []string) (accounts.Aggregation, []accounts.RouteSeat, string, error) {
	if strings.TrimSpace(agg.Document) == "" {
		return agg, nil, "", nil
	}
	doc, err := parsePipeline(agg.Document)
	if err != nil {
		return accounts.Aggregation{}, nil, "", err
	}
	chosen, path := selectSteps(doc.Steps, text, labels)
	var seq int
	seats, members, err := seatSteps(agg.ID, chosen, 0, map[string]bool{agg.ID: true}, catalog, text, labels, &seq)
	if err != nil {
		return accounts.Aggregation{}, nil, "", err
	}
	members = filterMembers(members, allowedGrants)
	seats = filterSeats(seats, allowedGrants)
	if len(members) == 0 {
		return accounts.Aggregation{}, nil, "", fmt.Errorf("aggregation %s has no reachable members", agg.ID)
	}
	agg.Members = members
	if !hasGroup(seats) {
		return agg, nil, path, nil
	}
	return agg, seats, path, nil
}

// ClassifierTargets lists concrete classifier models referenced by this
// document and by nested documents, in walk order, without duplicates.
func ClassifierTargets(id, document string, catalog map[string]accounts.Aggregation) ([]accounts.ClassifierTarget, error) {
	if strings.TrimSpace(document) == "" {
		return nil, nil
	}
	doc, err := parsePipeline(document)
	if err != nil {
		return nil, err
	}
	var out []accounts.ClassifierTarget
	seen := map[string]bool{}
	if err := walkClassifiers(id, doc.Steps, 0, map[string]bool{id: true}, catalog, seen, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func parsePipeline(document string) (pipelineDoc, error) {
	var doc pipelineDoc
	if err := json.Unmarshal([]byte(document), &doc); err != nil {
		return pipelineDoc{}, fmt.Errorf("aggregation document: %w", err)
	}
	if doc.Version == 0 {
		doc.Version = accounts.PipelineVersion
	}
	if doc.Version != accounts.PipelineVersion {
		return pipelineDoc{}, fmt.Errorf("aggregation document version %d is not supported", doc.Version)
	}
	if len(doc.Steps) == 0 {
		return pipelineDoc{}, fmt.Errorf("aggregation document has no steps")
	}
	doc.Steps = normalizePipelineSteps(doc.Steps)
	return doc, nil
}

// normalizePipelineSteps makes the stored document and the live compiler
// agree on provider, region, and model spelling, and turns a multi-account
// member into one seat per checked account. A hand-written document can
// otherwise carry "Qoder" or "qoder/glm" and compile to a seat no account
// can serve, or keep only the first checked account and widen the rest of
// the route to the whole provider.
func normalizePipelineSteps(steps []pipelineStep) []pipelineStep {
	// One counter shared across branch recursion so every canvas seat card in
	// the document gets a distinct, stable SeatGroup.
	var groupSeq int
	return normalizePipelineStepsGrouped(steps, &groupSeq)
}

func normalizePipelineStepsGrouped(steps []pipelineStep, groupSeq *int) []pipelineStep {
	steps = expandMemberAccounts(steps, groupSeq)
	for i := range steps {
		step := &steps[i]
		switch step.Kind {
		case "member":
			rawProvider := strings.ToLower(strings.TrimSpace(step.Provider))
			if rawProvider != "" {
				step.Provider = accounts.NormalizeProviderFamily(rawProvider)
			}
			step.Region = strings.ToLower(strings.TrimSpace(step.Region))
			if strings.TrimSpace(step.Model) != "" {
				step.Model = accounts.BareAggregationModel(rawProvider, step.Region, step.Model)
			}
			step.AccountID = strings.TrimSpace(step.AccountID)
		case "group":
			step.AggregationID = strings.ToLower(strings.TrimSpace(step.AggregationID))
		case "branch":
			if step.Classifier != nil {
				rawProvider := strings.ToLower(strings.TrimSpace(step.Classifier.Provider))
				if rawProvider != "" {
					step.Classifier.Provider = accounts.NormalizeProviderFamily(rawProvider)
				}
				step.Classifier.Region = strings.ToLower(strings.TrimSpace(step.Classifier.Region))
				if strings.TrimSpace(step.Classifier.Model) != "" {
					step.Classifier.Model = accounts.BareAggregationModel(rawProvider, step.Classifier.Region, step.Classifier.Model)
				}
			}
			for j := range step.Paths {
				step.Paths[j].Steps = normalizePipelineStepsGrouped(step.Paths[j].Steps, groupSeq)
			}
			step.Fallback = normalizePipelineStepsGrouped(step.Fallback, groupSeq)
		}
	}
	return steps
}

// expandMemberAccounts splits a member that pins several accounts into one
// step per account, in check order. A single account, or none, stays one step.
// Every step produced from one original canvas card shares one SeatGroup so
// strict first-seat locking can keep all of that card's accounts together.
func expandMemberAccounts(steps []pipelineStep, groupSeq *int) []pipelineStep {
	out := make([]pipelineStep, 0, len(steps))
	for _, step := range steps {
		if step.Kind != "member" {
			out = append(out, step)
			continue
		}
		*groupSeq++
		group := *groupSeq
		ids := selectedAccountIDs(step)
		step.AccountIDs = nil
		step.SeatGroup = group
		if len(ids) <= 1 {
			if len(ids) == 1 {
				step.AccountID = ids[0]
			} else {
				step.AccountID = ""
			}
			out = append(out, step)
			continue
		}
		base := strings.TrimSpace(step.ID)
		if base == "" {
			base = "member"
		}
		for index, id := range ids {
			clone := step
			clone.AccountIDs = nil
			clone.AccountID = id
			clone.ID = fmt.Sprintf("%s-acct%d", base, index+1)
			clone.SeatGroup = group
			out = append(out, clone)
		}
	}
	return out
}

// selectedAccountIDs prefers the checked-account list. Duplicates collapse
// in place. An empty list falls back to the single account id.
func selectedAccountIDs(step pipelineStep) []string {
	seen := make(map[string]struct{}, len(step.AccountIDs)+1)
	ids := make([]string, 0, len(step.AccountIDs))
	add := func(raw string) {
		id := strings.TrimSpace(raw)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	for _, id := range step.AccountIDs {
		add(id)
	}
	if len(ids) == 0 {
		add(step.AccountID)
	}
	return ids
}

func collectSteps(self string, steps []pipelineStep, depth int, stack map[string]bool, catalog map[string]accounts.Aggregation, seq *int) ([]accounts.AggregationMember, error) {
	var out []accounts.AggregationMember
	for _, step := range steps {
		switch step.Kind {
		case "member":
			member, err := leafMember(step, seq)
			if err != nil {
				return nil, err
			}
			out = append(out, member)
		case "group":
			nested, err := openGroup(self, step, depth, stack, catalog)
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(nested.Document) == "" {
				for _, member := range nested.Members {
					member.Priority = *seq
					*seq++
					out = append(out, member)
				}
				continue
			}
			doc, err := parsePipeline(nested.Document)
			if err != nil {
				return nil, err
			}
			stack[nested.ID] = true
			inner, err := collectSteps(nested.ID, doc.Steps, depth+1, stack, catalog, seq)
			delete(stack, nested.ID)
			if err != nil {
				return nil, err
			}
			out = append(out, inner...)
		case "branch":
			if err := validateClassifier(step.Classifier, catalog); err != nil {
				return nil, err
			}
			paths := step.Paths
			if len(step.Fallback) > 0 {
				paths = append(paths, pipelinePath{ID: step.ID + "-fallback", Label: "Default", Fallback: true, Steps: step.Fallback})
			}
			if len(paths) == 0 {
				return nil, fmt.Errorf("branch %s has no paths", step.ID)
			}
			for _, path := range paths {
				inner, err := collectSteps(self, path.Steps, depth, stack, catalog, seq)
				if err != nil {
					return nil, err
				}
				out = append(out, inner...)
			}
		default:
			return nil, fmt.Errorf("unknown pipeline step %q", step.Kind)
		}
	}
	return out, nil
}

func seatSteps(self string, steps []pipelineStep, depth int, stack map[string]bool, catalog map[string]accounts.Aggregation, text string, labels map[string]string, seq *int) ([]accounts.RouteSeat, []accounts.AggregationMember, error) {
	var seats []accounts.RouteSeat
	var members []accounts.AggregationMember
	for _, step := range steps {
		switch step.Kind {
		case "member":
			member, err := leafMember(step, seq)
			if err != nil {
				return nil, nil, err
			}
			members = append(members, member)
			seats = append(seats, accounts.RouteSeat{ID: step.ID, Kind: "member", Priority: member.Priority, Weight: member.Weight, Member: member})
		case "group":
			nested, err := openGroup(self, step, depth, stack, catalog)
			if err != nil {
				return nil, nil, err
			}
			seat := accounts.RouteSeat{ID: step.ID, Kind: "group", Priority: *seq, Weight: weightOf(step.Weight), GroupID: nested.ID, GroupStrategy: nested.Strategy}
			if strings.TrimSpace(nested.Document) == "" {
				for _, member := range nested.Members {
					member.Priority = *seq
					*seq++
					seat.GroupMembers = append(seat.GroupMembers, member)
					members = append(members, member)
				}
			} else {
				doc, err := parsePipeline(nested.Document)
				if err != nil {
					return nil, nil, err
				}
				chosen, _ := selectSteps(doc.Steps, text, labels)
				stack[nested.ID] = true
				innerSeats, innerMembers, err := seatSteps(nested.ID, chosen, depth+1, stack, catalog, text, labels, seq)
				delete(stack, nested.ID)
				if err != nil {
					return nil, nil, err
				}
				if hasGroup(innerSeats) {
					seat.GroupSeats = innerSeats
				} else {
					seat.GroupMembers = innerMembers
				}
				members = append(members, innerMembers...)
			}
			if len(seat.GroupMembers) == 0 && len(seat.GroupSeats) == 0 {
				return nil, nil, fmt.Errorf("aggregation %s has no reachable members", nested.ID)
			}
			seats = append(seats, seat)
		case "branch":
			chosen, _ := selectSteps([]pipelineStep{step}, text, labels)
			innerSeats, innerMembers, err := seatSteps(self, chosen, depth, stack, catalog, text, labels, seq)
			if err != nil {
				return nil, nil, err
			}
			seats = append(seats, innerSeats...)
			members = append(members, innerMembers...)
		default:
			return nil, nil, fmt.Errorf("unknown pipeline step %q", step.Kind)
		}
	}
	return seats, members, nil
}

func selectSteps(steps []pipelineStep, text string, labels map[string]string) ([]pipelineStep, string) {
	var out []pipelineStep
	path := ""
	for _, step := range steps {
		if step.Kind != "branch" {
			out = append(out, step)
			continue
		}
		chosen, label := choosePath(step, text, labels)
		if path == "" {
			path = label
		}
		out = append(out, chosen...)
	}
	return out, path
}

func choosePath(step pipelineStep, text string, labels map[string]string) ([]pipelineStep, string) {
	paths := step.Paths
	if len(step.Fallback) > 0 {
		paths = append(paths, pipelinePath{Label: "Default", Fallback: true, Steps: step.Fallback})
	}
	if step.Classifier != nil && labels != nil {
		if label := strings.TrimSpace(labels[classifierKey(*step.Classifier)]); label != "" {
			for _, path := range paths {
				if path.Fallback {
					continue
				}
				if strings.EqualFold(path.Intent, label) || strings.EqualFold(path.Label, label) {
					return path.Steps, path.Label
				}
			}
		}
	}
	lower := strings.ToLower(text)
	for _, path := range paths {
		if path.Fallback {
			continue
		}
		for _, word := range path.Keywords {
			word = strings.ToLower(strings.TrimSpace(word))
			if word != "" && strings.Contains(lower, word) {
				return path.Steps, path.Label
			}
		}
	}
	for _, path := range paths {
		if path.Fallback {
			return path.Steps, path.Label
		}
	}
	if len(paths) > 0 {
		last := paths[len(paths)-1]
		return last.Steps, last.Label
	}
	return nil, ""
}

func openGroup(self string, step pipelineStep, depth int, stack map[string]bool, catalog map[string]accounts.Aggregation) (accounts.Aggregation, error) {
	if depth+1 > accounts.MaxPipelineDepth {
		return accounts.Aggregation{}, fmt.Errorf("aggregation nest is deeper than %d", accounts.MaxPipelineDepth)
	}
	id := strings.TrimSpace(step.AggregationID)
	if id == "" {
		return accounts.Aggregation{}, fmt.Errorf("group step %s needs an aggregation id", step.ID)
	}
	if id == self || stack[id] {
		return accounts.Aggregation{}, fmt.Errorf("aggregation %s refers to itself", id)
	}
	nested, ok := catalog[id]
	if !ok || !nested.Enabled {
		return accounts.Aggregation{}, fmt.Errorf("aggregation %s is not available", id)
	}
	return nested, nil
}

func leafMember(step pipelineStep, seq *int) (accounts.AggregationMember, error) {
	rawProvider := strings.ToLower(strings.TrimSpace(step.Provider))
	model := strings.TrimSpace(step.Model)
	if rawProvider == "" || model == "" {
		return accounts.AggregationMember{}, fmt.Errorf("member step %s needs a provider and a model", step.ID)
	}
	region := strings.ToLower(strings.TrimSpace(step.Region))
	member := accounts.AggregationMember{
		Provider:  accounts.NormalizeProviderFamily(rawProvider),
		Region:    region,
		Model:     accounts.BareAggregationModel(rawProvider, region, model),
		AccountID: strings.TrimSpace(step.AccountID),
		Priority:  *seq,
		Weight:    weightOf(step.Weight),
		SeatGroup: step.SeatGroup,
	}
	*seq++
	return member, nil
}

func weightOf(weight int) int {
	if weight <= 0 {
		return 100
	}
	return weight
}

func validateClassifier(c *pipelineClassifier, catalog map[string]accounts.Aggregation) error {
	if c == nil {
		return nil
	}
	rawProvider := strings.ToLower(strings.TrimSpace(c.Provider))
	model := strings.TrimSpace(c.Model)
	if rawProvider == "" || model == "" {
		return fmt.Errorf("classifier needs a provider and a model")
	}
	provider := accounts.NormalizeProviderFamily(rawProvider)
	if provider == accounts.AggregationProvider || rawProvider == accounts.AggregationProvider {
		return fmt.Errorf("classifier must be a concrete model")
	}
	if _, ok := catalog[rawProvider]; ok {
		return fmt.Errorf("classifier must be a concrete model")
	}
	if _, ok := catalog[provider]; ok {
		return fmt.Errorf("classifier must be a concrete model")
	}
	region := strings.ToLower(strings.TrimSpace(c.Region))
	c.Provider = provider
	c.Model = accounts.BareAggregationModel(rawProvider, region, model)
	c.Region = region
	return nil
}

func classifierKey(c pipelineClassifier) string {
	return accounts.ClassifierTarget{Provider: c.Provider, Region: c.Region, Model: c.Model}.Key()
}

func walkClassifiers(self string, steps []pipelineStep, depth int, stack map[string]bool, catalog map[string]accounts.Aggregation, seen map[string]bool, out *[]accounts.ClassifierTarget) error {
	for _, step := range steps {
		switch step.Kind {
		case "branch":
			if err := validateClassifier(step.Classifier, catalog); err != nil {
				return err
			}
			if step.Classifier != nil {
				target := accounts.ClassifierTarget{Provider: step.Classifier.Provider, Region: step.Classifier.Region, Model: step.Classifier.Model}
				if !seen[target.Key()] {
					seen[target.Key()] = true
					*out = append(*out, target)
				}
			}
			for _, path := range step.Paths {
				if err := walkClassifiers(self, path.Steps, depth, stack, catalog, seen, out); err != nil {
					return err
				}
			}
			if err := walkClassifiers(self, step.Fallback, depth, stack, catalog, seen, out); err != nil {
				return err
			}
		case "group":
			nested, err := openGroup(self, step, depth, stack, catalog)
			if err != nil {
				return err
			}
			if strings.TrimSpace(nested.Document) == "" {
				continue
			}
			doc, err := parsePipeline(nested.Document)
			if err != nil {
				return err
			}
			stack[nested.ID] = true
			err = walkClassifiers(nested.ID, doc.Steps, depth+1, stack, catalog, seen, out)
			delete(stack, nested.ID)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func filterMembers(members []accounts.AggregationMember, allowedGrants []string) []accounts.AggregationMember {
	if len(allowedGrants) == 0 {
		return members
	}
	out := make([]accounts.AggregationMember, 0, len(members))
	for _, member := range members {
		if memberGrantAllowed(member.Provider, member.Region, allowedGrants) {
			out = append(out, member)
		}
	}
	return out
}

func filterSeats(seats []accounts.RouteSeat, allowedGrants []string) []accounts.RouteSeat {
	if len(allowedGrants) == 0 {
		return seats
	}
	out := make([]accounts.RouteSeat, 0, len(seats))
	for _, seat := range seats {
		switch seat.Kind {
		case "member":
			if memberGrantAllowed(seat.Member.Provider, seat.Member.Region, allowedGrants) {
				out = append(out, seat)
			}
		case "group":
			seat.GroupMembers = filterMembers(seat.GroupMembers, allowedGrants)
			seat.GroupSeats = filterSeats(seat.GroupSeats, allowedGrants)
			if len(seat.GroupMembers) > 0 || len(seat.GroupSeats) > 0 {
				out = append(out, seat)
			}
		}
	}
	return out
}

// memberGrantAllowed accepts both a stored provider family and its raw
// spelling, and honors region-scoped API key grants. An empty provider never
// inherits accounts.NormalizeProviderFamily's qoder default: an unnamed member
// must not become an allowed qoder route.
func memberGrantAllowed(provider, region string, allowedGrants []string) bool {
	raw := strings.ToLower(strings.TrimSpace(provider))
	if raw == "" {
		return false
	}
	return accounts.GrantsAllowed(raw, region, allowedGrants)
}

func hasGroup(seats []accounts.RouteSeat) bool {
	for _, seat := range seats {
		if seat.Kind == "group" || hasGroup(seat.GroupSeats) {
			return true
		}
	}
	return false
}
