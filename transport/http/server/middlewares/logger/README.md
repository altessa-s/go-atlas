# logger

```go
import "github.com/altessa-s/go-atlas/transport/http/server/middlewares/logger"
```

Package `logger` provides HTTP middleware for structured request/response logging. Logs the method, route template, status code, and duration. The `http.path` field uses `/_unknown` when the request has no matched template.
Configurable path filtering can exclude health-check and metrics endpoints.

## Options

| Option                    | Default                  | Description                                                  |
|---------------------------|--------------------------|--------------------------------------------------------------|
| `WithTimeFormat`          | `timeformat.RFC3339`     | Time format of logged timestamps                             |
| `WithLogClientDetails`    | off                      | Log peer and real IPs, Host, User-Agent, and the route template |
| `WithLogRequest`          | off                      | Log the request body (redacted, see below)                   |
| `WithLogResponse`         | off                      | Log the response body (redacted, see below)                  |
| `WithBodyRedactor`        | full mask when bodies on | Scrubs logged bodies                                         |
| `WithLogQuery`            | off                      | Log a redaction marker when a query is present                         |
| `WithRedactQueryParams`   | --                       | Retained for configuration compatibility                        |
| `WithLogResponseCodes`    | `DefaultLogStatusCodes`  | Status codes that are logged                                 |
| `WithIgnoreResponseCodes` | --                       | Status codes that are not logged                             |
| `WithIgnoreMethods`       | --                       | HTTP methods to skip                                         |
| `WithIgnorePaths`         | --                       | Paths to skip                                                |
| `WithIgnorePatterns`      | health, metrics, pprof   | Regex patterns for paths to skip                             |
| `WithContextLogger`       | nil                      | Store the request-enriched logger in the context             |
| `WithMaxPathLength`       | 2048 bytes               | Cap of the logged `http.target` (`DefaultMaxPathLength`)       |
| `WithMaxUserAgentLength`  | 512 bytes                | Cap of the logged User-Agent (`DefaultMaxUserAgentLength`)   |

## Client details

Enable `WithLogClientDetails(true)` (YAML `logClientDetails: true`) to include the route template as `http.target` alongside client details.
Matched templates are capped by `WithMaxPathLength`. Requests without a matched template use `/_unknown` for both `http.path` and `http.target`.
Host, peer IP, and User-Agent are capped and stripped of control characters. Truncation is marked with `TruncationSuffix` (`...`), which counts
toward the cap. A cap below 1 is ignored.

## Body logging is redacted by default

`WithLogRequest` / `WithLogResponse` capture request and response bodies, which routinely contain credentials, tokens, or PII. To keep those out of
logs, enabling body logging **without** a `WithBodyRedactor` installs a fully-masking redactor: every body is replaced with
`DefaultRedactedBodyPlaceholder`. Provide a real redactor to log scrubbed content, or an identity redactor to opt into raw bodies:

```go
// Scrub sensitive fields:
logger.New(h, logger.WithLogRequest(), logger.WithBodyRedactor(myScrubber))

// Opt into raw bodies (explicit, not the default):
logger.New(h, logger.WithLogRequest(), logger.WithBodyRedactor(func(b string) string { return b }))
```

## Query strings

`WithLogQuery()` (YAML `logQuery: true`) records `http.query=REDACTED` when a query is present. Both parameter names and values stay private.
`WithRedactQueryParams` (YAML `redactQueryParams`) remains accepted for compatibility.

## Levels

`Slog` logs 5xx, 401 and 403 at Error, other 4xx at Warn and everything else at Info. `SlogWithLevels(l, map[int]slog.Level{401: slog.LevelInfo})` (YAML
`statusLevels: {401: info}`) overrides the level per status code. `DefaultLogStatusCodes`, logged when `WithLogResponseCodes` is unset, include the 303,
307 and 308 redirects.
