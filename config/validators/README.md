# validators

```go
import "github.com/altessa-s/go-atlas/config/validators"
```

Reusable ozzo-validation rules for application configuration. See [config](..) for the toolkit’s configuration schemas.

## Rules

| Rule                                             | Accepted values                                                                              |
|--------------------------------------------------|----------------------------------------------------------------------------------------------|
| `HTTPSURL(allowHTTP, allowLoopbackHTTP)`         | Empty string or absolute HTTPS URL with an authority.                                        |
| `HTTPSEndpointURL(allowHTTP, allowLoopbackHTTP)` | Empty string or absolute HTTPS URL with a hostname and without userinfo, query, or fragment. |

For either rule, `allowHTTP` permits HTTP on any host. With `allowHTTP` disabled, `allowLoopbackHTTP` permits HTTP for `localhost` (case-insensitive)
and loopback IPs such as `127.0.0.1` and `[::1]`. The endpoint rule rejects bare `?` and `#` delimiters as well as nonempty queries and fragments.

## Usage

```go
err := validation.Validate(endpoint, validation.Required, validators.HTTPSEndpointURL(false, true))
```
