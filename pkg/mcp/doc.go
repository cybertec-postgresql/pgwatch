// Package mcp serves a read-only Model Context Protocol endpoint for coding
// agents: list_sources, list_metrics, series and tag_text over the PostgreSQL
// sink and the configuration. Embedders may serve tools of their own next to
// them. See spec/design-mcp-server.md.
package mcp
