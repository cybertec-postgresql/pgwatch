---
title: Connect a coding agent
---

This how-to lets a coding agent such as Claude Code, Cursor or Copilot ask pgwatch about its
sources and measurements through a read-only [Model Context Protocol](https://modelcontextprotocol.io)
(MCP) endpoint of the web server.

The agent gets four tools:

| Tool | What it reads |
|---|---|
| `list_sources` | configured, monitored and stored sources, with the time of their newest measurement |
| `list_metrics` | the metrics stored per source, their numeric columns marked `counter` or `gauge`, and their tag keys |
| `series` | up to 10 sources and 4 metrics over a time range, counters as rates per second, gauges as average and maximum |
| `tag_text` | the full text of a tag value that `series` cut at 64 characters (ending in `…`), such as a query text |

Every tool only reads. None runs SQL of the agent's choosing.

## Prerequisites

- A [PostgreSQL sink](../reference/sinks_options.md). Without one the endpoint stays off.
- The web server enabled, that is no `--web-disable=all`.

## Steps

1. Create a token file readable only by the pgwatch user:

    ```bash
    openssl rand -hex 32 > /etc/pgwatch/mcp-token
    chmod 600 /etc/pgwatch/mcp-token
    ```

2. Start pgwatch with the token file:

    ```bash
    pgwatch --sources=... --sink=postgresql://... --web-mcp-token-file=/etc/pgwatch/mcp-token
    ```

    or set `PW_WEBMCPTOKENFILE=/etc/pgwatch/mcp-token`. The endpoint is
    `http://<web-addr>/<web-base-path>/mcp`, for example `http://localhost:8080/mcp`.

3. Register the endpoint with the agent. For Claude Code:

    ```bash
    claude mcp add --transport http pgwatch http://localhost:8080/mcp \
      --header "Authorization: Bearer $(cat /etc/pgwatch/mcp-token)"
    ```

    Clients configured with a JSON file take the same URL and header:

    ```json
    {
      "mcpServers": {
        "pgwatch": {
          "url": "http://localhost:8080/mcp",
          "headers": { "Authorization": "Bearer <token>" }
        }
      }
    }
    ```

4. Ask the agent a question, such as "which instance went silent" or "which query grew in the
   last hour".

To replace the token, write a new one into the file and restart pgwatch.

## What the endpoint shares

!!! warning
    The token gives read access to the measurements of every source. Tag values reach the agent
    and therefore its model provider, and they include query texts, which may hold literals from
    your applications. Give the token only to agents you would let read the measurements
    database.

- Reads use the sink's credentials, inside read-only transactions, and hold at most four of the
  sink's connections beside the writer. Give the sink user no more rights than the writer needs.
- No connection string, password or other part of the configuration beyond source names is
  returned.
- The web login token is not accepted on this endpoint, and the MCP token opens no other route.
- A request from a browser page of a foreign origin answers 403.
- Every tool call writes one log line with the tool, sources, metrics, time range, duration,
  answer size, outcome, client name and remote address, never the answer itself.

## Limits

- A call runs at most 8 seconds; a longer one answers `timeout`, and the agent should narrow
  the range.
- At most four calls run at once; a fifth answers `busy`.
- `series` answers at most 60 time buckets, 20 series per source and metric, and 40 series per
  call.
- A request body is at most 1 MiB.

## Embedding

An embedder of `pkg/app` or `pkg/webserver` can serve tools of its own on the same endpoint
with `app.WithMCPTools` or `webserver.WithMCPTools`; the tool type is `mcp.Tool` of `pkg/mcp`.
See [Embedding](../developer/embedding.md).
