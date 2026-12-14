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

// BaseTools returns list_sources, list_metrics, series and tag_text over r.
func BaseTools(r Reader) []Tool {
	return []Tool{
		{
			Name: "list_sources",
			Description: "Lists the monitored PostgreSQL sources: those configured in pgwatch and those found in the " +
				"measurements store. Per source: configured, monitored (gathered right now), has_data and newest, the " +
				"time of its last measurement in the last 24 hours (null when silent for longer). Takes no arguments.",
			Input:  mustSchema(`{"type":"object","properties":{},"additionalProperties":false}`),
			Output: mustSchema(sourcesOutput),
			Call: func(ctx context.Context, _ json.RawMessage) (any, error) {
				return r.ListSources(ctx)
			},
		},
		{
			Name: "list_metrics",
			Description: "Lists, per source, the metrics stored for it: name, newest (time of its last measurement), " +
				"its numeric columns each marked counter or gauge, and its tag keys. Narrow it with sources; " +
				"without sources it answers for every source of list_sources.",
			Input:  mustSchema(listMetricsInput),
			Output: mustSchema(metricsOutput),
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
			Name: "series",
			Description: "Reads measurements of up to 10 sources and 4 metrics (up to 6 columns each) between from and " +
				"to, on a grid of at most 60 buckets. Answers one block per source and metric, in the order asked. " +
				"A counter column comes back as a rate per second (a reset adds nothing), a gauge column as average " +
				"and maximum. Each block holds up to 20 series, one per tag set, ordered by the first column, " +
				"descending; one call holds up to 40 series, later blocks are cut first. Narrow a block with exact " +
				"tags. Tag values are cut at 64 characters; tag_text gives the full text. Every block carries newest.",
			Input:  mustSchema(seriesInput),
			Output: mustSchema(seriesOutput),
			Call: func(ctx context.Context, args json.RawMessage) (any, error) {
				q, err := parseSeries(args)
				if err != nil {
					return nil, err
				}
				return r.Series(ctx, q)
			},
		},
		{
			Name: "tag_text",
			Description: "Returns the full text of a tag value that series cut at 64 characters, such as a query text: " +
				"the newest value of the last 24 hours of that source, metric and tag whose cut form equals value. " +
				"The text is capped at 4 KB.",
			Input:  mustSchema(tagTextInput),
			Output: mustSchema(tagTextOutput),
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
		"value":{"type":"string","description":"the cut value as series showed it"}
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

	tagTextOutput = `{"type":"object","required":["text","newest"],"properties":{
		"text":{"type":"string"},` + newest + `}}`
)
