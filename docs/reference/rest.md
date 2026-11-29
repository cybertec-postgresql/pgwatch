---
title: REST API Reference
---

# REST API Reference

pgwatch provides a RESTful API for managing monitoring sources, metrics, and presets. All endpoints require authentication unless explicitly noted.

## Authentication

Most endpoints require authentication via JWT token. Obtain a token using the login endpoint:

```bash
$ curl -X POST http://localhost:8080/login \
  -H "Content-Type: application/json" \
  -d '{"user": "your_username", "password": "your_password"}'

eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJhdXRob3JpemVkIjp0cnVlLCJleHAiOjE3NTI3MDY0OTYsInVzZXJuYW1lIjoieW91cl91c2VybmFtZSJ9.sPpNgpqtjZJqNfgfmypdR3rvlPQxxMtsg2v2WLPVbUA
```

`/login` accepts `POST` only. Any other method is answered by the web UI (or `404` with `--web-disable=ui`), so a UI served by pgwatch can use `/login` as a client route.

Use the returned token in the Authorization header for subsequent requests:

```bash
# Set token as environment variable (copy the token from login response)
export TOKEN="eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJhdXRob3JpemVkIjp0cnVlLCJleHAiOjE3NTI3MDY0OTYsInVzZXJuYW1lIjoieW91cl91c2VybmFtZSJ9.sPpNgpqtjZJqNfgfmypdR3rvlPQxxMtsg2v2WLPVbUA"

# Or capture token automatically in one command
TOKEN=$(curl -s -X POST http://localhost:8080/login \
  -H "Content-Type: application/json" \
  -d '{"user": "your_username", "password": "your_password"}')

# Use in requests (note: pgwatch uses 'Token' header, not 'Authorization: Bearer')
$ curl -H "Token: $TOKEN" http://localhost:8080/source
```

## Health Check APIs

### Liveness probe

Check if the service is running (no authentication required).

```bash
curl -X GET http://localhost:8080/liveness
```

**Response:** `{"status": "ok"}` if service is alive

### Readiness probe

Check if the service is ready to serve requests (no authentication required).

```bash
$ curl -X GET http://localhost:8080/readiness
 
```

**Response:** `{"status": "ok"}` if service is ready

## API Patterns

pgwatch uses different request patterns for different resource types:

### Collection vs Item Endpoints

- **Collection endpoints** (`/metric`, `/preset`): Used for listing all resources with GET and creating new resources with POST
- **Item endpoints** (`/metric/{name}`, `/preset/{name}`): Used for reading, updating, or deleting specific resources

### Request Body Formats

**Sources** use direct object format:

```json
{
  "Name": "my-postgres",
  "Kind": "postgres",
  "ConnStr": "postgresql://...",
  "IsEnabled": true
}
```

**Metrics and Presets** use collection format for creation (POST to collection endpoint):

```json
{
  "resource_name": {
    "field1": "value1",
    "field2": "value2"
  }
}
```

But use direct object format for updates (PUT to item endpoint):

```json
{
  "field1": "updated_value1",
  "field2": "updated_value2"
}
```

!!! Note
    When using a YAML folder-based configuration for metrics and/or sources, 
    pgwatch operates in **read-only** mode for metrics/presets and/or sources.  
    Attempting to update, create, or delete metrics/presets or sources will result in an error.


## Sources API

### List all sources

Get all monitoring sources.

```bash
$ curl -H "Token: $TOKEN" -X GET http://localhost:8080/source
  
```

**Response:** JSON array of source objects

### Create source

Add a new monitoring source.

```bash
$ curl -X POST http://localhost:8080/source \
  -H "Token: $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "Name": "my-postgres",
    "Kind": "postgres",
    "Group": "default",
    "ConnStr": "postgresql://user:pass@localhost:5432/dbname",
    "PresetMetrics": "exhaustive",
    "IsEnabled": true
  }'
```

### Get specific source

Retrieve a specific source by name.

```bash
$ curl -H "Token: $TOKEN" -X GET http://localhost:8080/source/my-postgres
  
```

**Response:** JSON object with source details

### Update specific source

Update an existing source using PUT method.

```bash
$ curl -X PUT http://localhost:8080/source/my-postgres \
  -H "Token: $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "Name": "my-postgres",
    "Kind": "postgres",
    "Group": "default",
    "ConnStr": "postgresql://user:pass@localhost:5432/dbname",
    "PresetMetrics": "exhaustive",
    "IsEnabled": false
  }'
```

### Delete specific source

Remove a monitoring source.

```bash
$ curl -H "Token: $TOKEN" -X DELETE http://localhost:8080/source/my-postgres
  
```

### Test connection

Test connectivity to a PostgreSQL instance. This endpoint allows you to verify that the connection string is valid and the database is reachable from the pgwatch environment.

```bash
$ curl -X POST http://localhost:8080/test-connect \
  -H "Token: $TOKEN" \
  -H "Content-Type: application/json" \
  -d 'postgresql://user:pass@localhost:5432/dbname'
```

With [write-only passwords](#write-only-passwords) on, add `?source=my-postgres` to test the
connection string of a stored source without knowing its password.

### Write-only passwords

By default `GET /source` and `GET /source/{name}` return every `ConnStr` as stored, password included.
Start pgwatch with `--web-write-only-passwords` (`PW_WEBWRITEONLYPASSWORDS`) so that a token holder can
configure sources without being able to read their passwords. The setting is off by default.

With the setting on:

- Reads return the `ConnStr` with the value of every password replaced by `xxxxx`: the password in a URL's
  userinfo, the `password` and `sslpassword` parameters of a URL, and the `password` and `sslpassword`
  keywords of a `key=value` string. A string without a password is returned as it is. A string that is
  not a connection string is returned as `xxxxx`.
- `PUT /source/{name}` replaces each `xxxxx` with the password stored for the same position. A client can
  therefore read a source, change another field and write it back. Any other value is a new password, and
  a missing password removes it. `ConnStr` set to `xxxxx` alone keeps the whole stored string.
- The stored password is kept only while the rest of the `ConnStr` is unchanged. Otherwise the answer is
  `400` with `re-enter the password when the connection string changes`. `xxxxx` with no stored password
  to replace gives `400` with `no stored password to keep`.
- `POST /source` answers `400` with `ConnStr contains the password placeholder` when `ConnStr` holds `xxxxx`
  in a password position.
- `POST /test-connect?source=my-postgres` resolves `xxxxx` against the stored source in the same way. An
  unknown source gives `404`. Without `source` the body is used as it is.

```bash
$ curl -H "Token: $TOKEN" http://localhost:8080/source/my-postgres
{"Name":"my-postgres", ... "ConnStr":"postgresql://user:xxxxx@localhost:5432/dbname", ...}
```

!!! Note
    A password that is literally `xxxxx` cannot be set through the REST API while the setting is on.
    Passwords are stored as before; only the REST API changes. A client that needs the clear text reads it
    from the configuration database or the YAML file.

## Metrics API

### List all metrics

Get all available metrics definitions.

```bash
$ curl -H "Token: $TOKEN" -X GET http://localhost:8080/metric
  
```

**Response:** JSON array of metric objects

### Create metric

Add a new metric definition. POST to the collection endpoint expects a map with metric name as key.

!!! Note
    You can create multiple metrics in a single request by providing
    multiple key-value pairs.

```bash
$ curl -X POST http://localhost:8080/metric \
  -H "Token: $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "custom_metric": {
      "SQLs": {
        "11": "SELECT count(*) as active_connections FROM pg_stat_activity"
      },
      "Description": "Number of active connections"
    }
  }'
```

**Bulk creation example:**

```bash
$ curl -X POST http://localhost:8080/metric \
  -H "Token: $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "metric_one": {
      "SQLs": {"11": "SELECT 1"},
      "Description": "First metric"
    },
    "metric_two": {
      "SQLs": {"11": "SELECT 2"},
      "Description": "Second metric"
    }
  }'
```

### Get specific metric

Retrieve a specific metric definition by name.

```bash
$ curl -H "Token: $TOKEN" -X GET http://localhost:8080/metric/custom_metric
  
```

**Response:** JSON object with metric definition

### Update specific metric

Update an existing metric definition using PUT method on the item endpoint.

```bash
$ curl -X PUT http://localhost:8080/metric/custom_metric \
  -H "Token: $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "SQLs": { 
        "11": "SELECT count(*) as connections FROM pg_stat_activity WHERE state = $$active$$"
    },
    "Description": "Number of active connections (updated)"
  }'
```

### Delete specific metric

Remove a metric definition.

```bash
$ curl -H "Token: $TOKEN" -X DELETE http://localhost:8080/metric/custom_metric
 
```

## Presets API

### List all presets

Get all available metric presets.

```bash
$ curl -H "Token: $TOKEN" -X GET http://localhost:8080/preset
  
```

**Response:** JSON array of preset objects

### Create preset

Add a new preset. POST to the collection endpoint expects a map with preset name as key.

!!! Note
    You can create multiple presets in a single request
    by providing multiple key-value pairs.

```bash
$ curl -X POST http://localhost:8080/preset \
  -H "Token: $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "custom_preset": {
      "Description": "Custom monitoring preset",
      "Metrics": {
        "db_stats": 60,
        "table_stats": 300,
        "custom_metric": 120
      }
    }
  }'
```

### Get specific preset

Retrieve a specific preset by name.

```bash
$ curl -H "Token: $TOKEN" -X GET http://localhost:8080/preset/custom_preset
 
```

**Response:** JSON object with preset definition

### Update specific preset

Update an existing preset using PUT method on the item endpoint.

```bash
$ curl -X PUT http://localhost:8080/preset/custom_preset \
  -H "Token: $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "Description": "Updated custom monitoring preset",
    "Metrics": {
      "db_stats": 30,
      "table_stats": 600,
      "index_stats": 300
    }
  }'
```

### Delete specific preset

Remove a preset definition.

```bash
$ curl -H "Token: $TOKEN" -X DELETE http://localhost:8080/preset/custom_preset
 
```

## Options Requests

All resource endpoints support OPTIONS requests to discover allowed methods:

```bash
$ curl -H "Token: $TOKEN" -X OPTIONS http://localhost:8080/source/my-postgres
 
```

**Response:** `Allow` header with supported methods (e.g., `GET, PUT, DELETE, OPTIONS`)

## HTTP Status Codes

- `200 OK` - Request successful
- `201 Created` - Resource created successfully
- `400 Bad Request` - The body is not valid JSON, or the configuration database refused a field. The body names the field, for example `group must match \w+` or `unknown preset my_preset`
- `401 Unauthorized` - Authentication required or invalid
- `404 Not Found` - Resource not found
- `405 Method Not Allowed` - HTTP method not supported for endpoint
- `409 Conflict` - The resource already exists, or a preset is still used by a source
- `500 Internal Server Error` - The configuration store failed. The body is `configuration store error`, and the details are in the pgwatch log
