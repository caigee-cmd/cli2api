package accounts

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

const (
	PipelineVersion  = 1
	MaxPipelineDepth = 3
)

// RouteSeat is one routing unit. A member seat is one concrete model. A group
// seat is another aggregation that keeps its own strategy.
type RouteSeat struct {
	ID            string
	Kind          string
	Priority      int
	Weight        int
	Member        AggregationMember
	GroupID       string
	GroupStrategy AggregationStrategy
	GroupMembers  []AggregationMember
	GroupSeats    []RouteSeat
}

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
}

// ClassifierTarget is a concrete model that names the path for one branch.
type ClassifierTarget struct {
	Provider string
	Region   string
	Model    string
}

func (t ClassifierTarget) Key() string {
	return strings.ToLower(strings.TrimSpace(t.Provider)) + "|" + strings.ToLower(strings.TrimSpace(t.Region)) + "|" + strings.TrimSpace(t.Model)
}

// CollectPipeline validates a document and returns the canonical JSON plus
// every concrete member any path can reach. Members are what the catalog and
// provider-policy check see.
func CollectPipeline(id, document string, catalog map[string]Aggregation) (string, []AggregationMember, error) {
	doc, err := parsePipeline(document)
	if err != nil {
		return "", nil, err
	}
	var seq int
	id = strings.ToLower(strings.TrimSpace(id))
	members, err := collectSteps(id, doc.Steps, 0, map[string]bool{id: true}, catalog, &seq, collectSubmitted)
	if err != nil {
		return "", nil, err
	}
	members, err = normalizeAggregationMembers(members, false)
	if err != nil {
		return "", nil, err
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return "", nil, err
	}
	return string(raw), members, nil
}

// PipelineCatalogMembers enumerates the members reachable through the current
// group snapshot. Unlike saving or compiling a request, it neither rewrites
// the document nor chooses or dispatches a classifier. Broken alternatives
// do not mask other valid intent paths, but a broken required step does.
func PipelineCatalogMembers(agg Aggregation, catalog map[string]Aggregation) ([]AggregationMember, error) {
	if strings.TrimSpace(agg.Document) == "" {
		return agg.Members, nil
	}
	doc, err := parsePipeline(agg.Document)
	if err != nil {
		return nil, err
	}
	var seq int
	id := strings.ToLower(strings.TrimSpace(agg.ID))
	return collectSteps(id, doc.Steps, 0, map[string]bool{id: true}, catalog, &seq, collectCatalog)
}

// CompilePipeline selects one path and builds the seats for a single request.
// labels maps ClassifierTarget.Key to the label a classifier returned. An
// empty label falls through to keywords and then the fallback path.
func CompilePipeline(agg Aggregation, catalog map[string]Aggregation, text string, labels map[string]string, allowed map[string]bool) (Aggregation, []RouteSeat, string, error) {
	return compilePipeline(agg, catalog, text, allowed, func(c *pipelineClassifier) (string, error) {
		return labels[c.target().Key()], nil
	})
}

// CompilePipelineWithClassifier resolves labels only for branch steps reached
// on the selected path, including branches in selected groups. The callback
// is synchronous and called once per distinct target in this compile. An
// empty result keeps the same keyword and fallback rules as CompilePipeline.
func CompilePipelineWithClassifier(agg Aggregation, catalog map[string]Aggregation, text string, allowed map[string]bool, classify func(ClassifierTarget) string) (Aggregation, []RouteSeat, string, error) {
	labels := make(map[string]string)
	return compilePipeline(agg, catalog, text, allowed, func(c *pipelineClassifier) (string, error) {
		if classify == nil {
			return "", nil
		}
		target := c.target()
		key := target.Key()
		label, ok := labels[key]
		if !ok {
			label = classify(target)
			labels[key] = label
		}
		return label, nil
	})
}

type pipelineClassifierLookup func(*pipelineClassifier) (string, error)

func compilePipeline(agg Aggregation, catalog map[string]Aggregation, text string, allowed map[string]bool, lookup pipelineClassifierLookup) (Aggregation, []RouteSeat, string, error) {
	if strings.TrimSpace(agg.Document) == "" {
		return agg, nil, "", nil
	}
	doc, err := parsePipeline(agg.Document)
	if err != nil {
		return Aggregation{}, nil, "", err
	}
	var path string
	var seq int
	id := strings.ToLower(strings.TrimSpace(agg.ID))
	seats, members, err := seatSteps(id, doc.Steps, 0, map[string]bool{id: true}, catalog, text, lookup, &seq, &path)
	if err != nil {
		return Aggregation{}, nil, "", err
	}
	members = filterMembers(members, allowed)
	seats = filterSeats(seats, allowed)
	if len(members) == 0 {
		return Aggregation{}, nil, "", fmt.Errorf("aggregation %s has no reachable members", agg.ID)
	}
	agg.Members = members
	if !hasGroup(seats) {
		return agg, nil, path, nil
	}
	return agg, seats, path, nil
}

// ClassifierTargets lists concrete classifier models referenced by this
// document and by nested documents, in walk order, without duplicates.
func ClassifierTargets(id, document string, catalog map[string]Aggregation) ([]ClassifierTarget, error) {
	if strings.TrimSpace(document) == "" {
		return nil, nil
	}
	doc, err := parsePipeline(document)
	if err != nil {
		return nil, err
	}
	var out []ClassifierTarget
	seen := map[string]bool{}
	id = strings.ToLower(strings.TrimSpace(id))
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
		doc.Version = PipelineVersion
	}
	if doc.Version != PipelineVersion {
		return pipelineDoc{}, fmt.Errorf("aggregation document version %d is not supported", doc.Version)
	}
	if len(doc.Steps) == 0 {
		return pipelineDoc{}, fmt.Errorf("aggregation document has no steps")
	}
	doc.Steps = normalizePipelineSteps(doc.Steps)
	return doc, nil
}

// normalizePipelineSteps expands a multi-account member into one seat per
// checked account. Model selectors are normalized when each leaf is reached,
// so a stored invalid leaf on an unselected branch does not block routing.
func normalizePipelineSteps(steps []pipelineStep) []pipelineStep {
	steps = expandMemberAccounts(steps)
	for i := range steps {
		step := &steps[i]
		switch step.Kind {
		case "group":
			step.AggregationID = strings.ToLower(strings.TrimSpace(step.AggregationID))
		case "branch":
			for j := range step.Paths {
				step.Paths[j].Steps = normalizePipelineSteps(step.Paths[j].Steps)
			}
			step.Fallback = normalizePipelineSteps(step.Fallback)
		}
	}
	return steps
}

// expandMemberAccounts splits a member that pins several accounts into one
// step per account, in check order. A single account, or none, stays one step.
func expandMemberAccounts(steps []pipelineStep) []pipelineStep {
	out := make([]pipelineStep, 0, len(steps))
	for _, step := range steps {
		if step.Kind != "member" {
			out = append(out, step)
			continue
		}
		ids := selectedAccountIDs(step)
		step.AccountIDs = nil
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

type pipelineCollectMode uint8

const (
	collectSubmitted pipelineCollectMode = iota
	collectStored
	collectCatalog
)

func collectSteps(self string, steps []pipelineStep, depth int, stack map[string]bool, catalog map[string]Aggregation, seq *int, mode pipelineCollectMode) ([]AggregationMember, error) {
	var out []AggregationMember
	for i := range steps {
		step := &steps[i]
		switch step.Kind {
		case "member":
			member, err := leafMember(*step, seq)
			if err != nil {
				return nil, err
			}
			step.Provider, step.Region, step.Model, step.AccountID = member.Provider, member.Region, member.Model, member.AccountID
			out = append(out, member)
		case "group":
			nested, err := openGroup(self, *step, depth, stack, catalog)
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
			// Only the submitted document is rewritten. A referenced legacy
			// child retains the same first-default semantics as live compile.
			nestedMode := mode
			if nestedMode == collectSubmitted {
				nestedMode = collectStored
			}
			inner, err := collectSteps(nested.ID, doc.Steps, depth+1, stack, catalog, seq, nestedMode)
			delete(stack, nested.ID)
			if err != nil {
				return nil, err
			}
			out = append(out, inner...)
		case "branch":
			if err := validateClassifier(step.Classifier, catalog); err != nil {
				return nil, err
			}
			paths, err := pipelinePaths(*step, mode == collectSubmitted)
			if err != nil {
				return nil, err
			}
			if len(paths) == 0 {
				return nil, fmt.Errorf("branch %s has no paths", step.ID)
			}
			validPath := false
			for _, path := range paths {
				inner, err := collectSteps(self, path.Steps, depth, stack, catalog, seq, mode)
				if err != nil {
					if mode == collectCatalog {
						continue
					}
					return nil, err
				}
				validPath = true
				out = append(out, inner...)
			}
			if !validPath {
				return nil, fmt.Errorf("branch %s has no valid path", step.ID)
			}
		default:
			return nil, fmt.Errorf("unknown pipeline step %q", step.Kind)
		}
	}
	return out, nil
}

func seatSteps(self string, steps []pipelineStep, depth int, stack map[string]bool, catalog map[string]Aggregation, text string, lookup pipelineClassifierLookup, seq *int, path *string) ([]RouteSeat, []AggregationMember, error) {
	var seats []RouteSeat
	var members []AggregationMember
	for _, step := range steps {
		switch step.Kind {
		case "member":
			member, err := leafMember(step, seq)
			if err != nil {
				return nil, nil, err
			}
			members = append(members, member)
			seats = append(seats, RouteSeat{ID: step.ID, Kind: "member", Priority: member.Priority, Weight: member.Weight, Member: member})
		case "group":
			nested, err := openGroup(self, step, depth, stack, catalog)
			if err != nil {
				return nil, nil, err
			}
			seat := RouteSeat{ID: step.ID, Kind: "group", Priority: *seq, Weight: weightOf(step.Weight), GroupID: nested.ID, GroupStrategy: nested.Strategy}
			if strings.TrimSpace(nested.Document) == "" {
				for _, member := range nested.Members {
					// Keep the child's configured tier for group scheduling. Only
					// the compatibility member list uses the parent traversal order.
					seat.GroupMembers = append(seat.GroupMembers, member)
					member.Priority = *seq
					*seq++
					members = append(members, member)
				}
			} else {
				doc, err := parsePipeline(nested.Document)
				if err != nil {
					return nil, nil, err
				}
				stack[nested.ID] = true
				innerSeats, innerMembers, err := seatSteps(nested.ID, doc.Steps, depth+1, stack, catalog, text, lookup, seq, nil)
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
			var label string
			if step.Classifier != nil {
				if err := validateClassifier(step.Classifier, catalog); err != nil {
					return nil, nil, err
				}
				var err error
				label, err = lookup(step.Classifier)
				if err != nil {
					return nil, nil, err
				}
			}
			chosen, pathLabel := choosePath(step, text, label)
			if path != nil && *path == "" {
				*path = pathLabel
			}
			innerSeats, innerMembers, err := seatSteps(self, chosen, depth, stack, catalog, text, lookup, seq, nil)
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

// pipelinePaths uses the first explicit default for legacy documents, just
// as routing always has. Reject duplicate defaults only in new writes.
func pipelinePaths(step pipelineStep, validateDefaults bool) ([]pipelinePath, error) {
	paths := make([]pipelinePath, 0, len(step.Paths)+1)
	seenDefault := false
	for _, path := range step.Paths {
		if path.Fallback {
			if seenDefault {
				if validateDefaults {
					return nil, fmt.Errorf("branch %s has more than one fallback path", step.ID)
				}
				continue
			}
			seenDefault = true
		}
		paths = append(paths, path)
	}
	if len(step.Fallback) > 0 {
		if !seenDefault {
			paths = append(paths, pipelinePath{Label: "Default", Fallback: true, Steps: step.Fallback})
		} else if validateDefaults {
			return nil, fmt.Errorf("branch %s has more than one fallback path", step.ID)
		}
	}
	return paths, nil
}

func choosePath(step pipelineStep, text, classifierLabel string) ([]pipelineStep, string) {
	paths, _ := pipelinePaths(step, false)
	if label := strings.TrimSpace(classifierLabel); label != "" {
		for _, path := range paths {
			if path.Fallback {
				continue
			}
			if strings.EqualFold(path.Intent, label) || strings.EqualFold(path.Label, label) {
				return path.Steps, path.Label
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

func openGroup(self string, step pipelineStep, depth int, stack map[string]bool, catalog map[string]Aggregation) (Aggregation, error) {
	if depth+1 > MaxPipelineDepth {
		return Aggregation{}, fmt.Errorf("aggregation nest is deeper than %d", MaxPipelineDepth)
	}
	id := strings.TrimSpace(step.AggregationID)
	if id == "" {
		return Aggregation{}, fmt.Errorf("group step %s needs an aggregation id", step.ID)
	}
	if id == self || stack[id] {
		return Aggregation{}, fmt.Errorf("aggregation %s refers to itself", id)
	}
	nested, ok := catalog[id]
	if !ok || !nested.Enabled {
		return Aggregation{}, fmt.Errorf("aggregation %s is not available", id)
	}
	return nested, nil
}

func leafMember(step pipelineStep, seq *int) (AggregationMember, error) {
	rawProvider := strings.ToLower(strings.TrimSpace(step.Provider))
	model := strings.TrimSpace(step.Model)
	if rawProvider == "" || model == "" {
		return AggregationMember{}, fmt.Errorf("member step %s needs a provider and a model", step.ID)
	}
	model, region, err := normalizeAggregationTarget(rawProvider, step.Region, model)
	if err != nil {
		return AggregationMember{}, fmt.Errorf("member step %s: %w", step.ID, err)
	}
	member := AggregationMember{
		Provider:  NormalizeProviderFamily(rawProvider),
		Region:    region,
		Model:     model,
		AccountID: strings.TrimSpace(step.AccountID),
		Priority:  *seq,
		Weight:    weightOf(step.Weight),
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

func validateClassifier(c *pipelineClassifier, catalog map[string]Aggregation) error {
	if c == nil {
		return nil
	}
	rawProvider := strings.ToLower(strings.TrimSpace(c.Provider))
	model := strings.TrimSpace(c.Model)
	if rawProvider == "" || model == "" {
		return fmt.Errorf("classifier needs a provider and a model")
	}
	provider := NormalizeProviderFamily(rawProvider)
	if provider == AggregationProvider {
		return fmt.Errorf("classifier must be a concrete model")
	}
	// A registered provider denotes a direct target even if a logical
	// aggregation happens to share its name.
	if _, registered := providers.Get(provider); !registered {
		if _, logical := catalog[provider]; logical {
			return fmt.Errorf("classifier must be a concrete model")
		}
	}
	model, region, err := normalizeAggregationTarget(rawProvider, c.Region, model)
	if err != nil {
		return fmt.Errorf("classifier: %w", err)
	}
	c.Provider = provider
	c.Model = model
	c.Region = region
	return nil
}

func (c pipelineClassifier) target() ClassifierTarget {
	return ClassifierTarget{Provider: c.Provider, Region: c.Region, Model: c.Model}
}

func walkClassifiers(self string, steps []pipelineStep, depth int, stack map[string]bool, catalog map[string]Aggregation, seen map[string]bool, out *[]ClassifierTarget) error {
	for _, step := range steps {
		switch step.Kind {
		case "branch":
			if err := validateClassifier(step.Classifier, catalog); err != nil {
				return err
			}
			if step.Classifier != nil {
				target := step.Classifier.target()
				if !seen[target.Key()] {
					seen[target.Key()] = true
					*out = append(*out, target)
				}
			}
			paths, _ := pipelinePaths(step, false)
			for _, path := range paths {
				if err := walkClassifiers(self, path.Steps, depth, stack, catalog, seen, out); err != nil {
					return err
				}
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

func filterMembers(members []AggregationMember, allowed map[string]bool) []AggregationMember {
	if allowed == nil {
		return members
	}
	out := make([]AggregationMember, 0, len(members))
	for _, member := range members {
		if memberProviderAllowed(member.Provider, allowed) {
			out = append(out, member)
		}
	}
	return out
}

func filterSeats(seats []RouteSeat, allowed map[string]bool) []RouteSeat {
	if allowed == nil {
		return seats
	}
	out := make([]RouteSeat, 0, len(seats))
	for _, seat := range seats {
		switch seat.Kind {
		case "member":
			if memberProviderAllowed(seat.Member.Provider, allowed) {
				out = append(out, seat)
			}
		case "group":
			seat.GroupMembers = filterMembers(seat.GroupMembers, allowed)
			seat.GroupSeats = filterSeats(seat.GroupSeats, allowed)
			if len(seat.GroupMembers) > 0 || len(seat.GroupSeats) > 0 {
				out = append(out, seat)
			}
		}
	}
	return out
}

// memberProviderAllowed accepts both a stored provider family and its raw
// spelling. An empty provider never inherits NormalizeProviderFamily's qoder
// default: an unnamed member must not become an allowed qoder route.
func memberProviderAllowed(provider string, allowed map[string]bool) bool {
	raw := strings.ToLower(strings.TrimSpace(provider))
	if raw == "" {
		return false
	}
	return allowed[raw] || allowed[NormalizeProviderFamily(raw)]
}

func hasGroup(seats []RouteSeat) bool {
	for _, seat := range seats {
		if seat.Kind == "group" || hasGroup(seat.GroupSeats) {
			return true
		}
	}
	return false
}
