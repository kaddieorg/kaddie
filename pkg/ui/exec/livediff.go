package exec

import (
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal/fieldpath"
	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
)

// maxLiveDiffPaths bounds the paths of one liveDiff, in bytes. Its values are
// parts of the live object and of the patch, which have limits of their own.
const maxLiveDiffPaths = 65536

// liveDiff is what a patch makes of the live object. List entries with a key
// are compared by it, not by position: a patch without the first of two
// containers removes that one and leaves the other. A null field is one the
// object doesn't have.
type liveDiff struct {
	req     v1alpha1.RequestFields
	changes []FieldChange
	// differs is also true for a field hidden from the diff.
	differs   bool
	pathBytes int
}

// diffLive reports false when the diff would be too large.
func diffLive(req v1alpha1.RequestFields, live, applied any, root schema.Node) (liveDiff, bool) {
	d := liveDiff{req: req, changes: []FieldChange{}}
	d.compare(nil, live, applied, root)
	return d, !d.tooLarge()
}

func (d *liveDiff) tooLarge() bool { return d.pathBytes > maxLiveDiffPaths }

func (d *liveDiff) compare(path []fieldpath.Segment, before, after any, node schema.Node) {
	if d.tooLarge() {
		return
	}
	beforeFields, wasObject := before.(map[string]any)
	afterFields, isObject := after.(map[string]any)
	beforeList, wasList := before.([]any)
	afterList, isList := after.([]any)
	switch {
	case (wasObject || before == nil) && (isObject || after == nil) && len(beforeFields)+len(afterFields) > 0:
		d.fields(path, beforeFields, afterFields, node, "")
	case (wasList || before == nil) && (isList || after == nil) && d.list(path, beforeList, afterList, node):
	case !reflect.DeepEqual(before, after):
		d.changed(path, before, after)
	}
}

// fields skips the field that is the key of a list entry: the path has it.
func (d *liveDiff) fields(path []fieldpath.Segment, before, after map[string]any, node schema.Node, key string) {
	names := maps.Clone(before)
	if names == nil {
		names = map[string]any{}
	}
	maps.Copy(names, after)
	for _, k := range slices.Sorted(maps.Keys(names)) {
		at := append(slices.Clip(path), fieldpath.Segment{Key: k})
		if k == key || after != nil && after[k] == nil && setsDefault(d.req.APIVersion, at, before[k], after) {
			continue
		}
		d.compare(at, before[k], after[k], node.Field(k))
	}
}

// list compares two lists entry by entry. It reports false when only the
// whole lists can be shown: their entries have no key of their own and were
// added or removed, or have another order, which can matter.
func (d *liveDiff) list(path []fieldpath.Segment, before, after []any, node schema.Node) bool {
	if len(before)+len(after) == 0 {
		return false
	}
	key := entryKeyField(node)
	was, wasKeyed := keyedEntries(before, key)
	is, isKeyed := keyedEntries(after, key)
	if !wasKeyed || !isKeyed {
		if len(before) != len(after) || !allObjects(before) || !allObjects(after) {
			return false
		}
		for i := range before {
			at := append(slices.Clip(path), fieldpath.Segment{Key: strconv.Itoa(i), Elem: true})
			d.compare(at, before[i], after[i], node.Elem())
		}
		return true
	}
	kept := func(names []string, in map[string]map[string]any) []string {
		return slices.DeleteFunc(slices.Clone(names), func(n string) bool { return in[n] == nil })
	}
	if !slices.Equal(kept(was.names, is.entries), kept(is.names, was.entries)) {
		return false
	}
	added := slices.DeleteFunc(slices.Clone(is.names), func(n string) bool { return was.entries[n] != nil })
	for _, name := range append(slices.Clone(was.names), added...) {
		at := append(slices.Clip(path), fieldpath.Segment{Key: entryLabel(name), Elem: true})
		l, a := was.entries[name], is.entries[name]
		switch {
		case a == nil && onlyKey(l, key):
			d.changed(at, l, nil)
		case l == nil && onlyKey(a, key):
			d.changed(at, nil, a)
		default:
			d.fields(at, l, a, node.Elem(), key)
		}
	}
	return true
}

func (d *liveDiff) changed(path []fieldpath.Segment, before, after any) {
	d.differs = true
	if d.tooLarge() || hiddenFromDiff(path, d.req.Subresource) {
		return
	}
	fc := FieldChange{Path: fieldpath.Format(path)}
	if before != nil {
		fc.Before = encodeValue(before)
	}
	if after != nil {
		fc.After = encodeValue(after)
	}
	d.pathBytes += len(fc.Path)
	d.changes = append(d.changes, fc)
}

type keyed struct {
	names   []string
	entries map[string]map[string]any
}

// keyedEntries reports false unless every entry has a key that no other has.
func keyedEntries(list []any, key string) (keyed, bool) {
	out := keyed{entries: map[string]map[string]any{}}
	for _, e := range list {
		name, ok := entryKey(e, key)
		if !ok || out.entries[name] != nil {
			return keyed{}, false
		}
		out.names = append(out.names, name)
		out.entries[name] = e.(map[string]any)
	}
	return out, true
}

func allObjects(list []any) bool {
	return !slices.ContainsFunc(list, func(e any) bool { _, ok := e.(map[string]any); return !ok })
}

func onlyKey(entry map[string]any, key string) bool {
	for k, v := range entry {
		if k != key && v != nil {
			return false
		}
	}
	return true
}

// entryLabel is how a path names a list entry: containers[api]. A name that
// would read as a position or as more of the path is quoted: ports["8080"].
func entryLabel(name string) string {
	_, notNumber := strconv.Atoi(name)
	if notNumber != nil && fieldpath.Format([]fieldpath.Segment{{Key: name}}) == name {
		return name
	}
	return strconv.Quote(name)
}

type serverDefault struct {
	path  fieldpath.Path
	value string
}

// serverDefaults are fields of a pod's or a Service's lists that the API
// server sets when they are absent, and their values as JSON.
var serverDefaults = func() []serverDefault {
	values := map[string]string{
		"**.containers[*].resources":                    `{}`,
		"**.containers[*].terminationMessagePath":       `"/dev/termination-log"`,
		"**.containers[*].terminationMessagePolicy":     `"File"`,
		"**.initContainers[*].resources":                `{}`,
		"**.initContainers[*].terminationMessagePath":   `"/dev/termination-log"`,
		"**.initContainers[*].terminationMessagePolicy": `"File"`,
		"**.ports[*].protocol":                          `"TCP"`,
		"**.httpGet.path":                               `"/"`,
		"**.httpGet.scheme":                             `"HTTP"`,
		"**.valueFrom.fieldRef.apiVersion":              `"v1"`,
		"**.valueFrom.resourceFieldRef.divisor":         `"0"`,
		"**.volumes[*].configMap.defaultMode":           `420`,
		"**.volumes[*].downwardAPI.defaultMode":         `420`,
		"**.volumes[*].hostPath.type":                   `""`,
		"**.volumes[*].projected.defaultMode":           `420`,
		"**.volumes[*].secret.defaultMode":              `420`,
		"**.serviceAccountToken.expirationSeconds":      `3600`,
	}
	for _, probe := range []string{"livenessProbe", "readinessProbe", "startupProbe"} {
		values["**."+probe+".failureThreshold"] = `3`
		values["**."+probe+".periodSeconds"] = `10`
		values["**."+probe+".successThreshold"] = `1`
		values["**."+probe+".timeoutSeconds"] = `1`
	}
	var out []serverDefault
	for path, value := range values {
		out = append(out, serverDefault{fieldpath.MustParse(path), value})
	}
	return out
}()

// setsDefault reports whether the API server sets the field at path to live
// again when parent, the object the patch leaves around it, lacks it. A patch
// that replaces a list drops the defaults of its entries, and they come back.
func setsDefault(apiVersion string, path []fieldpath.Segment, live any, parent map[string]any) bool {
	if live == nil || !slices.Contains([]string{"v1", "apps/v1", "batch/v1"}, apiVersion) {
		return false
	}
	inEntryOf := func(lists ...string) bool {
		n := len(path)
		return n >= 3 && path[n-2].Elem && slices.Contains(lists, path[n-3].Key)
	}
	switch path[len(path)-1].Key {
	case "imagePullPolicy":
		image, _ := parent["image"].(string)
		return inEntryOf("containers", "initContainers") && live == defaultPullPolicy(image)
	case "targetPort":
		return inEntryOf("ports") && reflect.DeepEqual(live, parent["port"])
	}
	value := string(encodeValue(live))
	return slices.ContainsFunc(serverDefaults, func(d serverDefault) bool {
		covers, _ := fieldpath.Relate(d.path, path)
		return covers && d.value == value
	})
}

func defaultPullPolicy(image string) string {
	name, _, digest := strings.Cut(image, "@")
	_, tag, tagged := strings.Cut(name[strings.LastIndex(name, "/")+1:], ":")
	if tag == "latest" || !tagged && !digest {
		return "Always"
	}
	return "IfNotPresent"
}
