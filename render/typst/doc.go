// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

// Package typst renders PDFs with a pinned Typst CLI in a bounded child
// process. A caller supplies a trusted Typst template and separate document
// data. The template reads data.json as JSON and can load files under assets/.
//
// On Linux, call [RunHelper] first in main to install the pre-exec resource
// limits. macOS supports local rendering without kernel resource limits.
// See the package README for the report format and deployment requirements.
package typst
