# objectstore

```go
import "github.com/altessa-s/go-atlas/store/objectstore"
```

Use SigV4 to check access to an existing S3-compatible bucket and work with its objects. The client enforces its egress policy on connection
and sends requests with the circuit breaker, retries, and redirects disabled.

## Operations

| Method | Behavior |
|---|---|
| `Put` | Uploads a fixed-length byte slice up to 64 MiB. Use `WithMetadata(map[string]string{...})` for signed `X-Amz-Meta-*` headers. |
| `Get` | Returns object bytes and their media type, with a per-call byte limit. |
| `Delete` | Removes an object. A missing key succeeds. |
| `Head` | Checks access using GetBucketLocation, which requires `s3:GetBucketLocation`. |
| `HeadBucket` | Sends a signed HEAD and returns the raw HTTP status. The caller interprets the status. |

Configure the endpoint, bucket, signing region, and static access keys with options or the [factory](../../factory/store/objectstore/).
Addressing defaults to virtual-hosted style. Use `WithPathStyle()` for path-style bucket checks or endpoints such as local MinIO.
Virtual-hosted bucket names must be 3–63 ASCII bytes, use lowercase DNS labels, and cannot resemble an IPv4 address.
Endpoint prefixes use SigV4 path encoding and reject `.` and `..` segments, including percent-encoded ones.
Requests default to a ten-second timeout. Zero keeps the current timeout, and negative timeouts return `ErrInvalidRequest`.
Use literal UTF-8 keys up to 1024 bytes, with nonempty segments other than `.` and `..`.

For a saved target, pass the configured policy to `New`. For a draft, pass `policy.ForUntrustedTargets()` to admit only public destinations
outside its deny rules. When the bucket settings come from each request, construct a client with that request's settings and selected policy.
For a caller that accepted an empty signing region, pass `WithRegion(cmp.Or(region, objectstore.DefaultRegion))`.

Match failure classes with `errors.Is`. Use `errors.As` with `*ResponseError` for the HTTP status of a failed object operation or
GetBucketLocation check. A mutation returns `ErrUncertain` if the reply is lost after sending the request or a gateway returns 502 or 504.
A bare 404 on upload returns `ErrNoSuchBucket`. Other object operations require a recognized S3 code to classify a 404.

## MinIO test

Set `ATLAS_IT_S3_ENDPOINT`, `ATLAS_IT_S3_REGION`, `ATLAS_IT_S3_ACCESS_KEY`, `ATLAS_IT_S3_SECRET_KEY`, and `ATLAS_IT_S3_BUCKET`.
The test uses a pre-existing bucket with access to objects under `covers/`. Loopback access is explicitly allowed.
