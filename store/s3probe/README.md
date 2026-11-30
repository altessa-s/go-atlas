# s3probe

```go
import "github.com/altessa-s/go-atlas/store/s3probe"
```

Checks access to S3-compatible buckets and uploads objects. Both operations use AWS SigV4 and the guarded outbound HTTP client from
go-atlas-net, with the SSRF guard and egress policy enforced at connection time.

## Quick Start

```go
p := s3probe.New(policy) // *httpclient.EgressPolicy, may be nil

bucket := s3probe.Request{
    Endpoint:  "https://s3.example.com",
    Bucket:    "reports",
    AccessKey: accessKey,
    SecretKey: secretKey,
    Region:    "",   // empty means us-east-1
    Timeout:   5 * time.Second,
    Trusted:   true, // stored configuration; false for a draft
}
res, err := p.HeadBucket(ctx, bucket)
```

`res.StatusCode` is the HTTP status of the path-style bucket check. The caller interprets that status.

```go
err := p.PutObject(ctx, s3probe.PutObjectRequest{
    Request:     bucket,
    Key:         "daily/report.pdf",
    ContentType: "application/pdf",
    Body:        report,
    Metadata:    map[string]string{"source": "daily"},
})
```

The byte slice provides the exact content length and is limited to `MaxPutObjectBytes` (64 MiB). Set `VirtualHosted` to prefix the bucket to the
endpoint hostname. Both operations disable redirects and client retries.

## Errors

| Error                | Meaning                                                                      |
|----------------------|------------------------------------------------------------------------------|
| `ErrInvalidRequest`  | request could not be constructed or validated for sending                   |
| `ErrPolicyRefused`   | the egress policy refused the destination before connecting (`KindPolicy`)   |
| `ErrUnreachable`     | name not resolved, connection refused or any other failure to connect        |
| `ErrTLS`             | handshake or certificate failure                                             |
| `ErrTimeout`         | the time limit ran out                                                       |

For `HeadBucket`, the transport sentinels match a `*TransportError` through `errors.Is`, and `Kind` carries the same distinction.

`PutObject` returns `ErrInvalidRequest` or `ErrPolicyRefused` for local validation or policy failures. An upload failure returns a
`*PutObjectError` with the HTTP status, when available, and one of the following classes for `errors.Is`.

| Error             | Meaning                                                 |
|-------------------|---------------------------------------------------------|
| `ErrAccessDenied` | S3 rejected access or the signature                     |
| `ErrNoSuchBucket` | S3 could not find the bucket                            |
| `ErrTooLarge`     | The body exceeded the local or server limit             |
| `ErrUnavailable`  | The endpoint could not be reached or was unavailable    |
| `ErrRejected`     | The endpoint declined the upload for another reason     |
| `ErrUncertain`    | The request was written and the confirmation was lost   |

A cancellation returns `context.Canceled` when the request has yet to be written.

## Egress

- Trusted: the configured policy applies. Private, loopback, link-local and reserved addresses need an allow rule with a CIDR; a deny rule
  wins over an allow rule.
- Untrusted: only public addresses outside the policy's deny rules. Allow rules have no effect.
