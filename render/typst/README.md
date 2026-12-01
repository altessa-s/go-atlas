# Typst PDF renderer

`github.com/altessa-s/go-atlas/render/typst` compiles a trusted Typst template with separate JSON data and assets.
It returns the PDF, its physical page count, and the first physical page of each reported block.

```go
func main() {
	typst.RunHelper()
	// Start the application.
}
```

```go
renderer, err := typst.New(ctx,
	typst.WithBinaryPath("/usr/local/bin/typst"),
	typst.WithFontPath("/srv/fonts"),
	typst.WithTempDir("/srv/render-tmp"),
)
// Handle invalid configuration, then inspect renderer.Availability().

result, err := renderer.Render(ctx, typst.Input{
	Template: template,
	Data: document,
	Assets: map[string][]byte{"qr/article.svg": qrSVG},
	CreationTime: issueTime,
})
```

Call `RunHelper` first in `main` so Linux can re-exec the application, set `RLIMIT_AS` and `RLIMIT_FSIZE`, and then replace the helper
with Typst. Keep the application startup and package initialization free of side effects that would interfere with this re-exec.
macOS runs Typst directly and enforces the process-group deadline and output checks without either kernel resource limit.
Other platforms report the renderer as unavailable.

`New` probes Typst **0.15.1** once with a three-second startup budget. It checks the embedded-font exclusion flag in compile help
and accepts a build without the flag only when `typst info` confirms that embedded fonts are absent.
The renderer logs an unavailable startup result once. Inspect `Availability()` to populate health details and metrics. An unavailable renderer reports
`missing` or `version_mismatch` and exposes the detected version when it can be parsed.

Supply absolute paths for the executable and a single font directory. The template should name the deployed font families.
`WithAllowEmbeddedFonts()` is for tests. The temporary parent must exist and be writable and defaults to `os.TempDir()`.
The defaults are 30 seconds including time waiting for a process slot, two concurrent renders per process, 1 GiB of Linux address
space, a 3 MiB PDF, and 200 physical pages. If renderer instances use different concurrency limits, active calls share the
lowest applicable limit. On Linux, the file-size rlimit allows an extra 64 KiB above the PDF byte limit.

Each call gets a private working directory with `main.typ`, `data.json`, and any files under `assets/`. The renderer sets Typst's
root to that directory and supplies empty package directories. For the pinned CLI it also sets `TYPST_CERT` to a deliberately
absent file in the working directory. Typst reads that file before making registry requests, so an import requiring a download
fails before a connection is made. Recheck this behavior when upgrading Typst.
See [the pinned downloader implementation](https://github.com/typst/typst/blob/v0.15.1/crates/typst-kit/src/downloader.rs#L140-L162).
Use application-owned templates without package imports. Read user text with `json("data.json")` and insert it as text.
Set `CreationTime` to the issue time for reproducible timestamps. Its zero value uses the Unix epoch.

Emit one block record at the start of each reported block and one end record after all document content, including references.
Typst's `here().page()` supplies the physical page number for each record.

```typst
#let data = json("data.json")
#context [#metadata((id: "article-1", page: here().page())) <atlas-block>]
#data.title
#context [#metadata((page: here().page(),)) <atlas-end>]
```

Inspect render failures with `errors.Is` and `ErrTooLarge`, `ErrTooManyPages`, `ErrTimeout`, `ErrUnavailable`, or `ErrCompile`.
Explicit caller cancellation returns `context.Canceled`. Child diagnostics may contain document text. For render failures, the
logger receives only the operation, exit status, and stderr byte count at debug level.

Run the real CLI integration tests with an absolute executable path.

```sh
ATLAS_TYPST_BINARY=/path/to/typst go test ./render/typst
```
