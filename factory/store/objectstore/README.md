# objectstore

```go
import objectfactory "github.com/altessa-s/go-atlas/factory/store/objectstore"
```

`objectfactory.New(&cfg, policy)` validates the [bucket settings](../../../config/s3/) and constructs a guarded
[object client](../../../store/objectstore/). The caller supplies the egress policy. Pass `policy.ForUntrustedTargets()` for draft targets.
