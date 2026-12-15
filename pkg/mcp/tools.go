package mcp

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

// Instructions is the text the server sends at initialize. It was part of what
// the comparison in spec/design-mcp-server.md tested; change it with care.
const Instructions = `pgwatch monitors PostgreSQL sources and stores their measurements. Start with list_sources,
then list_metrics, then series for the columns you need; series reads up to 10 sources and
4 metrics in one call, so compare sources in one call. Counters come back as rates per second
and gauges as average and maximum; never read a counter's raw value as a level. Every
measurement result carries newest, the time of the last stored measurement: when newest is
old, the source has gone silent, and its last values are not its current state. Every tool
only reads; nothing here changes a monitored database.`

// The tool descriptions were tested as written, together with Instructions.
const (
	descListSources = `Lists every PostgreSQL source pgwatch knows: the configured ones and the names found in the measurement store. Call it first to pick a source name. configured: in the configuration; monitored: being measured now; has_data: the store holds measurements of it; newest: the time of its last stored measurement. A newest far behind now means the source went silent; that is not health.`

	descListMetrics = `Lists the metrics the store holds, per source: per metric the time of its newest measurement, its numeric columns, each a counter or a gauge, and its tag keys. Pass sources to ask for some sources in one call; leave it out to get every source list_sources names. Call it before series to choose metrics and their columns. series returns counters as rates per second, never as raw totals.`

	descSeries = `Reads metrics of sources over one time range you give: up to 10 sources and up to 4 metrics in one call, one block per source and metric, so ask for every source and metric you want to compare at once. A block has at most 60 equal buckets and at most 20 series, one series per distinct set of tag values; a metric's tags keeps only the series whose tags equal the values given. The blocks of one call hold at most 40 series together; later blocks are cut first. A counter column comes back as a rate per second (a reset adds nothing; null in a bucket with no samples), a gauge column as average and maximum. from and to are RFC 3339 times, to exclusive, 1 minute to 16 days apart; to compare two periods, call it once per period. newest is the time of the last stored measurement of the block's source and metric: when it is null or far behind now the source is silent, and its last values are not its current state. Tag values longer than 64 characters end in …; tag_text returns the full text of one.`

	descTagText = `Returns the full text of one tag value that series showed cut (ending in …), for example a statement's query text, capped at 4 KB. Pass source, metric, the tag key and the value exactly as series showed it; one value per call. The text is the newest stored one that matches.`
)

// BaseTools returns list_sources, list_metrics, series and tag_text over r.
func BaseTools(r Reader) []Tool {
	return []Tool{
		{
			Name:        "list_sources",
			Description: descListSources,
			Input:       mustSchema(`{"type":"object","properties":{},"additionalProperties":false}`),
			Output:      mustSchema(sourcesOutput),
			Call: func(ctx context.Context, _ json.RawMessage) (any, error) {
				return r.ListSources(ctx)
			},
		},
		{
			Name:        "list_metrics",
			Description: descListMetrics,
			Input:       mustSchema(listMetricsInput),
			Output:      mustSchema(metricsOutput),
			Call: func(ctx context.Context, args json.RawMessage) (any, error) {
				var a struct {
					Sources []string `json:"sources"`
				}
				if err := json.Unmarshal(args, &a); err != nil {
					return nil, InvalidParameter("%v", err)
				}
				if d, ok := duplicate(a.Sources); ok {
					return nil, InvalidParameter("source %q is repeated", d)
				}
				return r.ListMetrics(ctx, a.Sources)
			},
		},
		{
			Name:        "series",
			Description: descSeries,
			Input:       mustSchema(seriesInput),
			Output:      mustSchema(seriesOutput),
			Call: func(ctx context.Context, args json.RawMessage) (any, error) {
				q, err := parseSeries(args)
				if err != nil {
					return nil, err
				}
				return r.Series(ctx, q)
			},
		},
		{
			Name:        "tag_text",
			Description: descTagText,
			Input:       mustSchema(tagTextInput),
			Output:      mustSchema(tagTextOutput),
			Call: func(ctx context.Context, args json.RawMessage) (any, error) {
				var q TagTextQuery
				if err := json.Unmarshal(args, &q); err != nil {
					return nil, InvalidParameter("%v", err)
				}
				return r.TagText(ctx, q)
			},
		},
	}
}

func parseSeries(args json.RawMessage) (q SeriesQuery, err error) {
	if err = json.Unmarshal(args, &q); err != nil {
		return q, InvalidParameter("%v", err)
	}
	if d, ok := duplicate(q.Sources); ok {
		return q, InvalidParameter("source %q is repeated", d)
	}
	names := make([]string, len(q.Metrics))
	for i, m := range q.Metrics {
		names[i] = m.Metric
		if d, ok := duplicate(m.Columns); ok {
			return q, InvalidParameter("column %q of metric %q is repeated", d, m.Metric)
		}
	}
	if d, ok := duplicate(names); ok {
		return q, InvalidParameter("metric %q is repeated", d)
	}
	switch span := q.To.Sub(q.From); {
	case span < MinRange:
		return q, InvalidParameter("to must be at least one minute after from")
	case span > MaxRange:
		return q, InvalidParameter("from and to must be at most 16 days apart")
	}
	q.From, q.To = q.From.UTC().Truncate(time.Second), q.To.UTC().Truncate(time.Second)
	return q, nil
}

func duplicate(s []string) (string, bool) {
	seen := make(map[string]bool, len(s))
	for _, v := range s {
		if seen[v] {
			return v, true
		}
		seen[v] = true
	}
	return "", false
}

func mustSchema(s string) *jsonschema.Schema {
	var sc jsonschema.Schema
	if err := json.Unmarshal([]byte(s), &sc); err != nil {
		panic(err)
	}
	return &sc
}

const (
	nameArray = `{"type":"array","items":{"type":"string","minLength":1}`
	newest    = `"newest":{"type":["string","null"],"format":"date-time"}`
	values    = `{"type":"array","items":{"type":["number","null"]}}`

	listMetricsInput = `{"type":"object","properties":{
		"sources":` + nameArray + `,"minItems":1,"description":"source names as list_sources gives them"}
	},"additionalProperties":false}`

	seriesInput = `{"type":"object","required":["sources","metrics","from","to"],"properties":{
		"sources":` + nameArray + `,"minItems":1,"maxItems":10,"description":"source names, answered in this order"},
		"metrics":{"type":"array","minItems":1,"maxItems":4,"description":"metrics, answered in this order within each source","items":{
			"type":"object","required":["metric","columns"],"properties":{
				"metric":{"type":"string","minLength":1},
				"columns":` + nameArray + `,"minItems":1,"maxItems":6,"description":"numeric columns as list_metrics gives them; the first orders the series"},
				"tags":{"type":"object","additionalProperties":{"type":"string"},"description":"exact tag values a series must have"}
			},"additionalProperties":false}},
		"from":{"type":"string","format":"date-time","description":"RFC 3339 start"},
		"to":{"type":"string","format":"date-time","description":"RFC 3339 end, 1 minute to 16 days after from"}
	},"additionalProperties":false}`

	tagTextInput = `{"type":"object","required":["source","metric","tag","value"],"properties":{
		"source":{"type":"string","minLength":1},
		"metric":{"type":"string","minLength":1},
		"tag":{"type":"string","minLength":1,"description":"tag key"},
		"value":{"type":"string","description":"the value exactly as series showed it"}
	},"additionalProperties":false}`

	sourcesOutput = `{"type":"object","required":["sources"],"properties":{
		"sources":{"type":"array","items":{"type":"object","required":["name","configured","monitored","has_data","newest"],"properties":{
			"name":{"type":"string"},"configured":{"type":"boolean"},"monitored":{"type":"boolean"},"has_data":{"type":"boolean"},` + newest + `}}}}}`

	metricsOutput = `{"type":"object","required":["sources"],"properties":{
		"sources":{"type":"array","items":{"type":"object","required":["source","metrics"],"properties":{
			"source":{"type":"string"},
			"metrics":{"type":"array","items":{"type":"object","required":["name","newest","columns","tag_keys"],"properties":{
				"name":{"type":"string"},` + newest + `,
				"columns":{"type":"array","items":{"type":"object","required":["name","kind"],"properties":{
					"name":{"type":"string"},"kind":{"enum":["counter","gauge"]}}}},
				"tag_keys":{"type":"array","items":{"type":"string"}}}}}}}}}}`

	seriesOutput = `{"type":"object","required":["from","to","blocks"],"properties":{
		"from":{"type":"string","format":"date-time"},"to":{"type":"string","format":"date-time"},
		"blocks":{"type":"array","items":{"type":"object","required":["source","metric","bucket_seconds","times","series","series_total","truncated","newest"],"properties":{
			"source":{"type":"string"},"metric":{"type":"string"},
			"bucket_seconds":{"type":"integer"},
			"times":{"type":"array","items":{"type":"string","format":"date-time"},"description":"bucket start times"},
			"series":{"type":"array","items":{"type":"object","required":["tags","columns"],"properties":{
				"tags":{"type":"object","additionalProperties":{"type":"string"}},
				"columns":{"type":"array","items":{"type":"object","required":["name","kind"],"properties":{
					"name":{"type":"string"},"kind":{"enum":["counter","gauge"]},
					"rate":` + values + `,"avg":` + values + `,"max":` + values + `}}}}}},
			"series_total":{"type":"integer"},"truncated":{"type":"boolean"},` + newest + `}}}}}`

	tagTextOutput = `{"type":"object","required":["source","metric","tag","text","bytes","truncated","time","newest"],"properties":{
		"source":{"type":"string"},"metric":{"type":"string"},"tag":{"type":"string"},
		"text":{"type":"string"},
		"bytes":{"type":"integer","description":"length of the stored value in bytes"},
		"truncated":{"type":"boolean","description":"the value is longer than 4 KB and text holds its start"},
		"time":{"type":"string","format":"date-time","description":"time of the measurement the text was read from"},` + newest + `}}`
)
