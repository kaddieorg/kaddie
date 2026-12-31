package exec

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"golang.org/x/sync/errgroup"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/proposal/changes"
	"github.com/kaddieorg/kaddie/pkg/proposal/fieldpath"
	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
)

const (
	concurrentLiveReads  = 8
	secretNotCompared    = "kaddie-ui never reads Secrets, so the request is not compared with the live object and no value is shown."
	defaultEntryNameKey  = "name"
	maxLiveOnlyEntryName = 200
)

// previewRendered compares every rendered request with the live object it
// names. It only reads, as the viewer (GitOps §8.4).
func (s *session) previewRendered(ctx context.Context, rendered []v1alpha1.RenderedRequest) ([]RenderedPreview, error) {
	reads := make([]liveRead, len(rendered))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(concurrentLiveReads)
	for i, r := range rendered {
		g.Go(func() (err error) {
			reads[i], err = s.readLive(gctx, r.RequestFields)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	out := make([]RenderedPreview, len(rendered))
	for i, r := range rendered {
		out[i] = renderedPreview(r.RequestFields, reads[i], schemaRoot(s.schemas, r.RequestFields))
		out[i].Index = i
	}
	return out, nil
}

// liveRead is the object a request names: its JSON, or nil when it doesn't
// exist or, with a reason, when it wasn't read.
type liveRead struct {
	object      []byte
	notCompared string
}

// readLive sends only the get of an object of a served kind, whatever the
// request says: anyone who may write status.render chooses its fields.
func (s *session) readLive(ctx context.Context, req v1alpha1.RequestFields) (liveRead, error) {
	switch {
	case isSecret(req):
		return liveRead{notCompared: NotComparedSecret}, nil
	case req.Resource == "" || req.Subresource != "" || len(proposal.AddressViolations(req)) > 0,
		req.Verb == v1alpha1.RequestVerbPatch && req.PatchType != v1alpha1.PatchTypeMergePatch:
		return liveRead{notCompared: NotComparedInvalid}, nil
	case req.Name == "":
		return liveRead{notCompared: NotComparedUnnamed}, nil
	}
	t, mismatch, err := resolve(s.disc, req)
	switch {
	case err != nil:
		return liveRead{}, fmt.Errorf("%w: discovery: %w", errUnavailable, err)
	case !t.served:
		// Such as a kind whose CustomResourceDefinition is in the same render.
		return liveRead{}, nil
	case mismatch != "":
		return liveRead{notCompared: NotComparedInvalid}, nil
	}
	path := collectionPath(req.APIVersion, req.Namespace, req.Resource) + "/" + url.PathEscape(req.Name)
	r, err := s.kube.do(ctx, http.MethodGet, path, nil, "", nil)
	switch {
	case err != nil:
		return liveRead{}, err
	case r.ok():
		return liveRead{object: r.body}, nil
	case r.status == http.StatusNotFound:
		return liveRead{}, nil
	case r.status == http.StatusForbidden:
		return liveRead{notCompared: NotComparedForbidden}, nil
	}
	return liveRead{notCompared: NotComparedReadFailed}, nil
}

func renderedPreview(req v1alpha1.RequestFields, live liveRead, root schema.Node) RenderedPreview {
	comparison, diff := compareLive(req, live, root)
	out := RenderedPreview{Diff: []FieldChange{}, Findings: []Finding{}, Live: comparison, ofRequest: diff == nil}
	if isSecret(req) {
		out.ValuesWithheld = secretNotCompared
		out.Diff = append(out.Diff, staticDiff(req, root)...)
		return out
	}
	if diff != nil {
		out.Diff = diff
		return out
	}
	body, err := decodeDoc([]byte(req.Body))
	if err != nil {
		return out
	}
	var before any
	if req.Verb == v1alpha1.RequestVerbPatch && live.object != nil {
		before, _ = decodeDoc(live.object)
	}
	for _, c := range changes.Static(req.Verb, req.PatchType, []byte(req.Body), root) {
		if hiddenFromDiff(c.Path, req.Subresource) {
			continue
		}
		fc := FieldChange{Path: fieldpath.Format(c.Path)}
		if v, ok := valueAt(before, c.Path); ok {
			fc.Before = encodeValue(v)
		}
		// A null in a merge patch removes the field.
		if v, ok := valueAt(body, c.Path); ok && (v != nil || req.Verb == v1alpha1.RequestVerbCreate) {
			fc.After = encodeValue(v)
		}
		out.Diff = append(out.Diff, fc)
	}
	return out
}

// compareLive also returns what a patch changes in the live object, or nil
// when that is not known or too large.
func compareLive(req v1alpha1.RequestFields, live liveRead, root schema.Node) (LiveComparison, []FieldChange) {
	out := LiveComparison{State: LiveAsExpected, LiveOnly: []LiveOnlyEntry{}}
	create := req.Verb == v1alpha1.RequestVerbCreate
	switch {
	case live.notCompared != "":
		out.State, out.Reason = LiveNotCompared, live.notCompared
		return out, nil
	case create && live.object != nil:
		out.State = LiveAlreadyExists
		return out, nil
	case !create && live.object == nil:
		out.State = LiveMissing
		return out, nil
	case req.Verb != v1alpha1.RequestVerbPatch:
		return out, nil
	}
	object, patch, err := decodePair(live.object, []byte(req.Body))
	patchFields, isObject := patch.(map[string]any)
	liveFields, _ := object.(map[string]any)
	if err != nil || !isObject {
		out.State, out.Reason = LiveNotCompared, NotComparedInvalid
		return out, nil
	}
	applied, err := changes.Apply(req.PatchType, live.object, []byte(req.Body), root)
	if err != nil {
		out.State, out.Reason = LiveNotCompared, NotComparedInvalid
		return out, nil
	}
	appliedObject, err := decodeDoc(applied)
	if err != nil {
		out.State, out.Reason = LiveNotCompared, NotComparedInvalid
		return out, nil
	}
	w := liveOnlyWalk{}
	w.patched(nil, patchFields, liveFields, root)
	out.LiveOnly = append(out.LiveOnly, w.found...)
	diff, ok := diffLive(req, object, appliedObject, root)
	out.NoEffect = !diff.differs
	if !ok {
		return out, nil
	}
	return out, diff.changes
}

// liveOnlyWalk finds the entries of live lists that a merge patch lacks and a
// sync is expected to remove.
type liveOnlyWalk struct {
	found []LiveOnlyEntry
	in    []ListEntry
}

// patched walks what a merge patch object merges into: a field it doesn't have
// stays as it is.
func (w *liveOnlyWalk) patched(path []fieldpath.Segment, patch, live map[string]any, node schema.Node) {
	for _, k := range slices.Sorted(maps.Keys(patch)) {
		at := append(slices.Clip(path), fieldpath.Segment{Key: k})
		switch p := patch[k].(type) {
		case map[string]any:
			if l, ok := live[k].(map[string]any); ok {
				w.patched(at, p, l, node.Field(k))
			}
		case []any:
			if l, ok := live[k].([]any); ok {
				w.replacedList(at, p, l, node.Field(k))
			}
		}
	}
}

// replaced walks what the patch replaces whole: what it lacks is gone.
func (w *liveOnlyWalk) replaced(path []fieldpath.Segment, patch, live any, node schema.Node) {
	fields, _ := live.(map[string]any)
	patchFields, _ := patch.(map[string]any)
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		at := append(slices.Clip(path), fieldpath.Segment{Key: k})
		switch l := fields[k].(type) {
		case map[string]any:
			w.replaced(at, patchFields[k], l, node.Field(k))
		case []any:
			p, _ := patchFields[k].([]any)
			w.replacedList(at, p, l, node.Field(k))
		}
	}
}

func (w *liveOnlyWalk) replacedList(path []fieldpath.Segment, patch, live []any, node schema.Node) {
	// A sync keeps an entry added by hand to a list that is merged by key.
	merge, mergeKey := node.ListMerge()
	keyed := merge && mergeKey != ""
	key := entryKeyField(node)
	same := matchEntries(patch, live, key)
	for i, l := range live {
		at := append(slices.Clip(path), fieldpath.Segment{Key: strconv.Itoa(i), Elem: true})
		entry := ListEntry{List: path[len(path)-1].Key, Name: entryName(l, key)}
		if same[i] == noEntry {
			if !keyed {
				w.found = append(w.found, LiveOnlyEntry{ListEntry: entry, Path: fieldpath.Format(at), In: append([]ListEntry{}, w.in...)})
			}
			continue
		}
		w.in = append(w.in, entry)
		w.replaced(at, patch[same[i]], l, node.Elem())
		w.in = w.in[:len(w.in)-1]
	}
}

const noEntry = -1

// matchEntries returns for each live entry the entry of patch that is the same
// one, or noEntry. An entry that holds all of a patch entry comes before one
// that only has its key: two ports may share a containerPort.
func matchEntries(patch, live []any, key string) []int {
	out := make([]int, len(live))
	for i := range out {
		out[i] = noEntry
	}
	used := make([]bool, len(patch))
	match := func(same func(p, l any) bool) {
		for i, l := range live {
			for j, p := range patch {
				if out[i] == noEntry && !used[j] && same(p, l) {
					out[i], used[j] = j, true
				}
			}
		}
	}
	match(holds)
	match(func(p, l any) bool {
		k, ok := entryKey(p, key)
		other, otherOK := entryKey(l, key)
		return ok && otherOK && k == other
	})
	return out
}

// holds reports whether live has every value of patch. The API server adds
// defaults to the entries it stores, so live may have more.
func holds(patch, live any) bool {
	switch p := patch.(type) {
	case map[string]any:
		l, ok := live.(map[string]any)
		for k, v := range p {
			lv, has := l[k]
			ok = ok && has && holds(v, lv)
		}
		return ok
	case []any:
		l, ok := live.([]any)
		return ok && slices.EqualFunc(p, l, holds)
	}
	return patch == live
}

func entryKeyField(list schema.Node) string {
	if _, key := list.ListMerge(); key != "" {
		return key
	}
	return defaultEntryNameKey
}

func entryKey(entry any, key string) (string, bool) {
	fields, _ := entry.(map[string]any)
	return scalarText(fields[key])
}

func scalarText(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return v, true
	case json.Number:
		return v.String(), true
	}
	return "", false
}

func entryName(entry any, key string) string {
	if name, ok := entryKey(entry, key); ok {
		return name
	}
	if text, ok := scalarText(entry); ok {
		return truncate(text, maxLiveOnlyEntryName)
	}
	return truncate(string(encodeValue(entry)), maxLiveOnlyEntryName)
}
