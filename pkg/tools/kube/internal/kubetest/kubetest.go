// Package kubetest is what the cluster-read tools' unit tests share: a fake
// type resolver, the real redactor, the secrets they plant and a helper that
// runs a tool the way the server does, schema check first.
package kubetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kaddieorg/kaddie/pkg/redact"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/discovery"
)

const (
	Token       = "ghp_0123456789abcdefghijklmnopqrstuvwxyzAB"
	URIPassword = "s3cr3tP4ssw0rdValue"
	Bearer      = "Zm9vYmFyLWJlYXJlci10b2tlbi12YWx1ZQ" //nolint:gosec // a planted test secret
	PEMBody     = "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQDplantedkeymaterial"
	PEM         = "-----BEGIN PRIVATE KEY-----\n" + PEMBody + "\n-----END PRIVATE KEY-----"
)

var Planted = []string{Token, URIPassword, Bearer, PEMBody}

func Leaks(text string) []string {
	var found []string
	for _, p := range Planted {
		if strings.Contains(text, p) {
			found = append(found, p)
		}
	}
	return found
}

func PlantedText() string {
	return "connecting to postgres://app:" + URIPassword + "@db:5432/orders\n" +
		"deploy key " + Token + "\n" +
		"Authorization: Bearer " + Bearer + "\n" +
		PEM + "\n"
}

type noCRDs struct{}

func (noCRDs) CRD(context.Context, schema.GroupKind) (*apiextensionsv1.CustomResourceDefinition, error) {
	return nil, nil
}

func Redactor(t testing.TB) *redact.Redactor {
	t.Helper()
	r, err := redact.New(redact.Config{Key: []byte(strings.Repeat("k", 40)), CRDs: noCRDs{}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

type Types struct {
	types       []discovery.Type
	DeniedTypes []discovery.Type
}

func NewTypes(ts ...discovery.Type) *Types { return &Types{types: slices.Clone(ts)} }

func (f *Types) Without(group, kind string) *Types {
	out := &Types{}
	for _, t := range f.types {
		if t.Group != group || t.Kind != kind {
			out.types = append(out.types, t)
		}
	}
	return out
}

func (f *Types) SetStatus(group, kind string, st discovery.Status) {
	for i := range f.types {
		if f.types[i].Group == group && f.types[i].Kind == kind {
			f.types[i].Status = st
		}
	}
}

func (f *Types) ResolveReadable(_ context.Context, kind string, group *string) (discovery.Type, error) {
	var found []discovery.Type
	for _, t := range f.types {
		if group != nil && t.Group != *group {
			continue
		}
		if strings.EqualFold(t.Kind, kind) || strings.EqualFold(t.Resource, kind) {
			found = append(found, t)
		}
	}
	switch len(found) {
	case 0:
		return discovery.Type{}, api.NewError(api.ReasonInvalidArguments, "no API type matches kind "+kind)
	case 1:
	default:
		return discovery.Type{}, api.NewError(api.ReasonInvalidArguments, "kind "+kind+" is ambiguous")
	}
	if found[0].Status != discovery.Readable {
		return discovery.Type{}, api.NewError(api.ReasonForbidden, found[0].Ref()+" is type-only")
	}
	return found[0], nil
}

func (f *Types) Denied(t discovery.Type) { f.DeniedTypes = append(f.DeniedTypes, t) }

func Readable(group, version, resource, kind string, namespaced bool) discovery.Type {
	return discovery.Type{Group: group, Version: version, Resource: resource, Kind: kind, Namespaced: namespaced, Status: discovery.Readable}
}

func Forbidden(group, resource string) error {
	return apierrors.NewForbidden(schema.GroupResource{Group: group, Resource: resource}, "x", errors.New("RBAC: denied"))
}

func Run(builtins []catalog.Builtin, wire, args string) (catalog.Result, error) {
	cat, err := catalog.New(builtins, nil, nil)
	if err != nil {
		return catalog.Result{}, err
	}
	e, ok := cat.Entry(wire)
	if !ok {
		return catalog.Result{}, fmt.Errorf("no tool %s", wire)
	}
	if err := e.Schema.Validate(json.RawMessage(args), 16<<10); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, err.Error())
	}
	return e.Handle(context.Background(), catalog.Call{Session: "s", Run: "r", Args: json.RawMessage(args)})
}

func Reason(err error) string {
	var ae *api.Error
	if errors.As(err, &ae) {
		return ae.Reason
	}
	return ""
}
