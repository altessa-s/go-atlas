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

Call `RunHelper` first in `main` so Linux can re-exec the application, set `RLIMIT_AS`, `RLIMIT_FSIZE`, and `RLIMIT_CORE=0`,
and set `no_new_privs` before starting Typst. The helper requires `/proc` and validates the re-exec parent and command.
Run the application without setuid, setgid, or file capabilities and without a sudo rule that permits `SETENV`.
Keep package initialization free of side effects that would interfere with this re-exec.
macOS runs Typst directly and enforces the process-group deadline and output checks without either kernel resource limit.
Other platforms report the renderer as unavailable.

`New` probes Typst **0.15.1** once with a three-second startup budget. It checks the embedded-font exclusion flag in compile help
and accepts a build without the flag only when `typst info` confirms that embedded fonts are absent.
If the startup budget or caller context expires while waiting for a process slot or running the probe, `New` returns the context error.
The renderer logs an unavailable startup result once. Inspect `Availability()` to populate health details and metrics. An unavailable renderer reports
`missing` or `version_mismatch` and exposes the detected version when it can be parsed.

Supply absolute paths for the executable and a single font directory. The template should name the deployed font families.
The temporary parent defaults to `os.TempDir()`. If the startup probe cannot create a working directory there, `New` returns a configuration error.
The defaults are 30 seconds including time waiting for a process slot, two concurrent renders per process, 1 GiB of Linux address
space, a 3 MiB PDF, and 200 physical pages. If renderer instances use different concurrency limits, active calls share the
lowest applicable limit. An explicit timeout must be positive. On Linux, the file-size rlimit allows an extra 64 KiB above the PDF byte limit.

Each call gets a private working directory with `main.typ`, `data.json`, and any files under `assets/`. The renderer sets Typst's
root to that directory and supplies empty package directories. For the pinned CLI it also sets `TYPST_CERT` to a deliberately
absent file in the working directory. Typst reads that file before making registry requests, so an import requiring a download
fails before a connection is made. Recheck this behavior when upgrading Typst.
See [the pinned downloader implementation](https://github.com/typst/typst/blob/v0.15.1/crates/typst-kit/src/downloader.rs#L140-L162).
Use application-owned templates without package imports. Read user text with `json("data.json")` and insert it as text.
Keep user data out of `eval()` and use application-controlled paths for `read()`, `image()`, `include()`, and `import()`.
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
Working directory cleanup failures log a fixed error message with the operation. Cleanup failure returns `ErrCompile`
after a successful render or during startup, and preserves any existing render error.

The integration tests require absolute paths to the pinned CLI and a directory containing a font.
Both tests skip if either environment variable is unset. On Linux, install `strace` and allow child-process tracing.
The Linux test traces a dynamic `@preview` import and requires the missing `TYPST_CERT` file error with no network socket or connection attempt.
CI must run both tests on Linux with Typst 0.15.1, DejaVu Serif, and `strace`.

```sh
ATLAS_TYPST_BINARY=/path/to/typst ATLAS_TYPST_FONTS=/path/to/fonts go test -count=1 -run '^TestIntegration' ./render/typst
```
