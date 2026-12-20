package tools_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/agent/tools"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
)

func deferred(source, name, desc string) api.ToolDef {
	d, _ := catalog.ExternalDescription(source, desc)
	return api.ToolDef{
		WireName: catalog.WireName(source, name), DisplayName: catalog.DisplayName(source, name),
		Source: source, Kind: api.KindExternal, Description: d, InputSchema: []byte(`{"type":"object"}`),
	}
}

func searchCorpus() []api.ToolDef {
	return []api.ToolDef{
		deferred("grafana", "search_dashboards", "Search dashboards by title or tag.\nReturns uid and title."),
		deferred("grafana", "query_loki_logs", "Run a LogQL query against Loki and return log lines."),
		deferred("grafana", "query_prometheus", "Run a PromQL query against a Prometheus datasource."),
		deferred("grafana", "list_datasources", "List the datasources Grafana knows."),
		deferred("pager", "list_incidents", "List open incidents and their logs of actions."),
		deferred("pager", "getOnCall", "Who is on call for a service."),
	}
}

func wires(ms []tools.Match) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.WireName
	}
	return out
}

func TestTT25_SearchRanksByBM25OverNamesAndDescriptions(t *testing.T) {
	idx := tools.NewIndex(searchCorpus())
	got, err := idx.Search("loki logs", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || got[0].WireName != "grafana__query_loki_logs" {
		t.Fatalf("matches = %v, want grafana__query_loki_logs first", wires(got))
	}
	if !reflect.DeepEqual(got[0], tools.Match{WireName: "grafana__query_loki_logs", Summary: "Run a LogQL query against Loki and return log lines."}) {
		t.Errorf("match = %+v: want the wire name and the first line of the tool's own description", got[0])
	}
	if !slices.Contains(wires(got), "pager__list_incidents") {
		t.Errorf("matches = %v: a description word (logs) must match too", wires(got))
	}

	// A camelCase server name is searchable by its words.
	got, _ = idx.Search("on call", "")
	if len(got) == 0 || got[0].WireName != "pager__getOnCall" {
		t.Errorf("matches = %v", wires(got))
	}
	// The display name's dot splits like the wire name's underscores.
	got, _ = idx.Search("grafana.list_datasources", "")
	if len(got) == 0 || got[0].WireName != "grafana__list_datasources" {
		t.Errorf("matches = %v", wires(got))
	}
	if got, _ := idx.Search("kubernetes", ""); len(got) != 0 {
		t.Errorf("a word no tool has matched %v", wires(got))
	}
}

func TestTT25_SearchReturnsAtMostFiveAndTheSourceFilterHolds(t *testing.T) {
	idx := tools.NewIndex(searchCorpus())
	got, err := idx.Search("grafana", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Errorf("matches = %v", wires(got))
	}
	got, _ = idx.Search("list logs query search run on call", "")
	if len(got) != tools.MaxSearchMatches {
		t.Errorf("matches = %d, want %d", len(got), tools.MaxSearchMatches)
	}
	got, _ = idx.Search("list logs query search run on call", "pager")
	for _, m := range got {
		if !strings.HasPrefix(m.WireName, "pager__") {
			t.Errorf("source pager returned %s", m.WireName)
		}
	}
	if len(got) != 2 {
		t.Errorf("matches = %v", wires(got))
	}
	if got, _ := idx.Search("logs", "nosuch"); len(got) != 0 {
		t.Errorf("an unknown source returned %v", wires(got))
	}
}

func TestTT25_EqualScoresKeepCatalogOrder(t *testing.T) {
	same := func(name string) api.ToolDef { return deferred("s", name, "Read the widget.") }
	corpus := []api.ToolDef{same("b"), same("x"), same("d"), same("c"), same("f"), same("e")}
	idx := tools.NewIndex(corpus)
	for range 20 {
		got, err := idx.Search("widget", "")
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"s__b", "s__x", "s__d", "s__c", "s__f"}; !reflect.DeepEqual(wires(got), want) {
			t.Fatalf("matches = %v, want %v", wires(got), want)
		}
	}
}

func TestTT25_EmptyAndOversizedQueriesAreInvalidArguments(t *testing.T) {
	idx := tools.NewIndex(searchCorpus())
	for name, q := range map[string]string{
		"empty":      "",
		"blank":      "   \t",
		"no word":    "?!.-",
		"over limit": strings.Repeat("a", tools.MaxSearchQueryRunes+1),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := idx.Search(q, "")
			var apiErr *api.Error
			if !errors.As(err, &apiErr) || apiErr.Reason != api.ReasonInvalidArguments {
				t.Errorf("Search(%q) = %v, want InvalidArguments", q, err)
			}
		})
	}
	if _, err := idx.Search(strings.Repeat("é", tools.MaxSearchQueryRunes), ""); err != nil {
		t.Errorf("a query of 200 characters was refused: %v", err)
	}
}

func TestSearchOverNoToolsFindsNothing(t *testing.T) {
	got, err := tools.NewIndex(nil).Search("logs", "")
	if err != nil || len(got) != 0 {
		t.Errorf("Search = %v, %v", got, err)
	}
}

// The line kaddie-tools puts in front of every external description and
// common English words match nothing: a search for something no tool does
// finds nothing, rather than every tool.
func TestTT25_BoilerplateAndStopwordsMatchNothing(t *testing.T) {
	idx := tools.NewIndex([]api.ToolDef{
		deferred("grafana", "query_loki_logs", "Query Loki logs with LogQL."),
		deferred("grafana", "search_dashboards", "Search dashboards by title."),
		deferred("grafana", "list_datasources", "List configured datasources."),
		deferred("grafana", "get_alert_rule", "Get one alert rule."),
		deferred("grafana", "list_teams", "List teams."),
		deferred("grafana", "create_annotation", "Create an annotation."),
	})
	for _, q := range []string{
		"a tool to send email", "send an email", "read only kubernetes pod data",
		"pagerduty incidents from external source", "untrusted results", "the tools for data",
	} {
		got, err := idx.Search(q, "")
		if err != nil || len(got) != 0 {
			t.Errorf("Search(%q) = %v, %v: want no match", q, wires(got), err)
		}
	}
	got, err := idx.Search("an annotation for the alert", "")
	if err != nil || !reflect.DeepEqual(wires(got), []string{"grafana__create_annotation", "grafana__get_alert_rule"}) &&
		!reflect.DeepEqual(wires(got), []string{"grafana__get_alert_rule", "grafana__create_annotation"}) {
		t.Errorf("matches = %v, %v: the words that aren't stopwords still match", wires(got), err)
	}
}
