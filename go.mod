module github.com/go-fleettools/fleettools

go 1.27.5

// ⛔ v0.1.0 CONTAINS TWO COMPILED EXECUTABLES, 8.4 MB of them: `gopin` and
// `docscan`, tracked at the repository root because there was no .gitignore at
// all and `git add -A` does not ask. The tag was cut over that tree.
//
// It cannot be unpublished. proxy.golang.org holds its own copy of the zip
// (5 168 705 bytes, measured) and sum.golang.org has the hash in an append-only
// transparency log:
//
//	github.com/go-fleettools/fleettools v0.1.0 h1:s3jd7LmaEsFsBMyyPfp1qucMNYOh0qO4QWeHBI8CNxU=
//
// Deleting the git tag would change nothing. So the honest remedy is the one Go
// provides for exactly this: say so, in the module, where `go get` will read it.
retract v0.1.0 // tracked 8.4 MB of compiled executables; use v0.1.1 or later

// v0.207.0 tracked cmd/sumwait/testdata/fuzz/FuzzParseArg/nul. "nul" is a
// Windows reserved name, which module.CheckFilePath refuses on every OS, so the
// module zip cannot be built and `go install …@v0.207.0` fails everywhere.
// TestModuleZipIsValid (internal/modzip) is the gate that keeps it from recurring.
retract v0.207.0 // module zip invalid: reserved file name "nul"; use v0.207.1 or later

require (
	github.com/diskfs/go-diskfs v1.9.6
	github.com/go-compressions/xz v0.4.3
	github.com/go-gitsafe/gitsafe v0.102.0
	github.com/go-hamadryad/hamadryad v0.19.2
	github.com/go-kramdown/kramdown v0.3.1
	github.com/go-ooxml/ooxml v0.10.0
	github.com/go-ooxml/opc v0.2.1
	github.com/go-pdfkit/extract v0.13.2
	github.com/go-pdfkit/html2pdf v0.4.1
	github.com/go-pdfkit/reader v0.24.1
	github.com/go-richdoc/markdown v0.13.0
	github.com/go-richdoc/richdoc v0.10.0
	github.com/gophercloud/gophercloud/v2 v2.16.0
	github.com/gophercloud/utils/v2 v2.0.0-20261130144151-10bef8345b5d
	github.com/mxschmitt/playwright-go v0.6401.0
	github.com/spf13/cobra v1.10.2
	github.com/spf13/pflag v1.1.0
	github.com/ulikunitz/xz v0.5.18
	go.yaml.in/yaml/v3 v3.0.6
	golang.org/x/crypto v0.62.0
	golang.org/x/mod v0.44.0
	golang.org/x/net v0.65.0
	golang.org/x/text v0.45.0
	golang.org/x/tools v0.54.0
	golang.org/x/vuln v1.11.0
)

require (
	github.com/anchore/go-lzo v0.1.0 // indirect
	github.com/andybalholm/brotli v1.3.0 // indirect
	github.com/breml/rootcerts v0.3.7 // indirect
	github.com/deckarep/golang-set/v2 v2.8.0 // indirect
	github.com/djherbis/times v1.6.0 // indirect
	github.com/dlclark/regexp2/v2 v2.5.2 // indirect
	github.com/dop251/goja v0.0.0-20260926152631-39ec2650adc9 // indirect
	github.com/dsnet/compress v0.0.2-0.20230904184137-39efe44ab707 // indirect
	github.com/elliotwutingfeng/asciiset v0.0.0-20260129054604-cfde2086bc57 // indirect
	github.com/evanw/esbuild v0.28.2 // indirect
	github.com/go-browserhttp/browserhttp v0.2.0 // indirect
	github.com/go-gfx/gfx v0.37.0 // indirect
	github.com/go-gfx/oksvg v0.2.0 // indirect
	github.com/go-images/gif v0.2.0 // indirect
	github.com/go-images/images v0.1.0 // indirect
	github.com/go-images/jpeg v0.3.0 // indirect
	github.com/go-images/jpeg2000 v0.14.0 // indirect
	github.com/go-images/png v0.2.0 // indirect
	github.com/go-opentype/fonts v0.14.0 // indirect
	github.com/go-opentype/opentype v0.27.0 // indirect
	github.com/go-pdfkit/pdffont v0.6.0 // indirect
	github.com/go-pdfkit/pdfkit v0.20.0 // indirect
	github.com/go-regexp/engine v0.3.2 // indirect
	github.com/go-rouge/rouge v0.7.1 // indirect
	github.com/go-ruby-regexp/regexp v0.1.1 // indirect
	github.com/go-simd/crc64 v0.3.2 // indirect
	github.com/go-simd/highway v0.0.14 // indirect
	github.com/go-sourcemap/sourcemap v2.1.4+incompatible // indirect
	github.com/go-stack/stack v1.8.1 // indirect
	github.com/go-webengine/engine v0.18.1 // indirect
	github.com/go-webengine/esbuildsandbox v0.1.0 // indirect
	github.com/go-widgets/painter v0.16.0 // indirect
	github.com/gofrs/uuid/v5 v5.5.1 // indirect
	github.com/google/pprof v0.0.0-20240727154555-813a5fbdbec8 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/klauspost/compress v1.20.3 // indirect
	github.com/kr/text v0.2.0 // indirect
	github.com/pierrec/lz4/v4 v4.1.34 // indirect
	github.com/pkg/xattr v0.4.12 // indirect
	github.com/refraction-networking/utls v1.8.2 // indirect
	github.com/sirupsen/logrus v1.9.4 // indirect
	github.com/srwiley/rasterx v0.0.0-20220730225603-2ab79fcdd4ef // indirect
	github.com/tannevaled/gobig2 v0.2.0 // indirect
	github.com/yuin/goldmark v1.8.7 // indirect
	golang.org/x/image v0.47.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/telemetry v0.0.0-20261209163622-71384a4e5764 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)
