# objectstore

```go
import "github.com/altessa-s/go-atlas/store/objectstore"
```

Use SigV4 to work with objects in a single existing S3-compatible bucket. The client uses a guarded egress policy and sends
requests with retries and redirects disabled.

## Operations

| Method | Behavior |
|---|---|
| `Put` | Uploads a fixed-length byte slice with its media type. |
| `Get` | Returns object bytes and their media type, with a per-call byte limit. |
| `Delete` | Removes an object. A missing key succeeds. |
| `Head` | Checks access using GetBucketLocation, which requires `s3:GetBucketLocation`. |

Configure the endpoint, bucket, signing region, and static access keys with options or the [factory](../../factory/store/objectstore/).
Addressing defaults to virtual-hosted style. Use `WithPathStyle()` for endpoints such as local MinIO. Requests default to a ten-second timeout.
Use literal UTF-8 keys up to 1024 bytes. Empty segments and segments consisting of a single or double dot are rejected.

Match errors with `errors.Is`. A mutation returns `ErrUncertain` if the reply is lost after sending the request or a gateway returns
HTTP 502 or 504. An HTTP 404 with no recognized S3 error code returns `ErrRejected`.

## MinIO test

Set `ATLAS_IT_S3_ENDPOINT`, `ATLAS_IT_S3_REGION`, `ATLAS_IT_S3_ACCESS_KEY`, `ATLAS_IT_S3_SECRET_KEY`, and `ATLAS_IT_S3_BUCKET`.
The test uses a pre-existing bucket with access to objects under `covers/`. Loopback access is explicitly allowed.
