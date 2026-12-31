# go-dicom

A pure Go implementation of the DICOM (Digital Imaging and Communications in
Medicine) standard: file I/O, dataset operations, image processing, DICOMDIR,
structured reports, printing, and DIMSE networking in one module.

[![Go Reference](https://pkg.go.dev/badge/github.com/cocosip/go-dicom.svg)](https://pkg.go.dev/github.com/cocosip/go-dicom)
[![CI](https://github.com/cocosip/go-dicom/actions/workflows/ci.yml/badge.svg)](https://github.com/cocosip/go-dicom/actions/workflows/ci.yml)
[![License](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

`go-dicom` is an independent implementation; [fo-dicom](https://github.com/fo-dicom/fo-dicom)
is used as an interoperability reference and test counterpart. It is released
software: this README covers the supported library surface, not a roadmap.

## Documentation

Start at the [documentation index](docs/README.md). Deeper guides and package
references live next to the code:

- [Architecture](docs/ARCHITECTURE.md) — layering, package responsibilities, key data flows
- [Networking guide](docs/network/README.md) — SCU/SCP usage, negotiation, C-GET storage contexts, DIMSE, status codes
- [Networking troubleshooting](docs/network/TROUBLESHOOTING.md)
- [Changelog](docs/CHANGELOG.md) · [Benchmarks](docs/BENCHMARKS.md)
- Package references: [network](pkg/network/README.md), [DIMSE](pkg/network/dimse/README.md),
  [imaging](pkg/imaging/README.md), [I/O](pkg/io/README.md), [media](pkg/media/README.md),
  [structured reporting](pkg/sr/README.md)

## Highlights

- **DICOM file I/O** — Part 10 and raw datasets, explicit/implicit VR,
  little/big endian, sequences, fragments, large-value and on-demand loading.
- **Imaging** — frame-aware pixel data, encapsulated frame decoding through
  [go-dicom-codecs](https://github.com/cocosip/go-dicom-codecs), windowing and
  LUTs, color conversion, rendering, geometry/affine transforms, volume
  reconstruction and MPR.
- **Networking** — SCU client and SCP server for C-ECHO, C-STORE, C-FIND,
  C-MOVE, C-GET and the N-Services, with presentation-context and role
  negotiation, TLS, and metadata-only observability (logs, events, metrics).
- **DICOMDIR and media** — create, read, traverse, repair and save media
  directories with optional icons; bounded-concurrency file scanner.
- **Structured reports and printing** — SR parsing/creation and dataset-backed
  Basic Print workflows.
- **Anonymization and serialization** — configurable confidentiality profiles
  (PS3.15), date/UID remapping, DICOM JSON (PS3.18) and XML.
- **Text and codecs** — 30+ character sets, 5356 standard tags, 1990 standard
  UIDs, validated VRs, and a pluggable transfer-syntax registry.
- **Optional logging** — one process-wide logger in `pkg/logging`, silent by
  default; contract details in the [package documentation](pkg/logging).

## Installation

```bash
go get github.com/cocosip/go-dicom
```

Requires Go 1.27 or later.

## Quick Start

### Read a DICOM file

```go
package main

import (
	"fmt"
	"log"
	"os"

	"github.com/cocosip/go-dicom/pkg/dicom/parser"
	"github.com/cocosip/go-dicom/pkg/dicom/tag"
)

func main() {
	file, err := os.Open("example.dcm")
	if err != nil {
		log.Fatal(err)
	}
	defer file.Close()

	result, err := parser.Parse(file)
	if err != nil {
		log.Fatal(err)
	}

	if name, ok := result.Dataset.GetString(tag.PatientName); ok {
		fmt.Println("Patient:", name)
	}
	fmt.Println("Format:", result.Format, "elements:", result.Dataset.Count())
}
```

### Work with pixel data

```go
pixels, err := pixeldata.FromDataset(result.Dataset)
if err != nil {
	log.Fatal(err)
}

fmt.Println("frames:", pixels.FrameCount(), "encapsulated:", pixels.Info.Encapsulated)
frame, err := pixels.Frame(context.Background(), 0)
if err != nil {
	log.Fatal(err)
}
```

`pixeldata.Data` handles native and encapsulated Pixel Data, so frame and
fragment boundaries stay correct. For a native, contiguous value,
`Dataset.GetBytes(tag.PixelData)` returns the encoded buffer (read-only).

### Write a DICOM file

```go
ds := dataset.New()
must := func(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
must(ds.AddValue(tag.SOPClassUID, "1.2.840.10008.5.1.4.1.1.2"))
must(ds.AddValue(tag.SOPInstanceUID, "1.2.3.4.5.6.7.8.9"))
must(ds.AddValue(tag.PatientName, "Doe^John"))

file, err := os.Create("output.dcm")
if err != nil {
	log.Fatal(err)
}
defer file.Close()
if err := writer.Write(file, ds); err != nil {
	log.Fatal(err)
}
```

`writer.Write` defaults to Explicit VR Little Endian and generates the File Meta
Information; `writer.WithTransferSyntax` selects another syntax.

## Compatibility

`parser.WithConvertWrongLengthToUN(true)` is on by default: a fixed-width numeric
or Other value (AT, US, SS, UL, SL, FL, FD, SV, UV, OD, OF, OL, OV) whose byte
length is not a whole multiple of its value unit is decoded as `*element.Unknown`
(UN) instead of failing the parse. Pass `parser.WithConvertWrongLengthToUN(false)`
to restore strict rejection:

```go
result, err := parser.Parse(reader) // default: convert
strict, err := parser.Parse(strictReader, parser.WithConvertWrongLengthToUN(false))
result, err = parser.ParseFile("example.dcm") // same default
strict, err = parser.ParseFile("example.dcm", parser.WithConvertWrongLengthToUN(false))
```

A converted element keeps the raw wire bytes and reports the original VR through
`Unknown.WrongLengthVR()`; ordinary UN returns nil. JSON and XML emit those raw
bytes as base64 `InlineBinary`. Group 0000 and File Meta (0002) are always strict
and never converted. Network data sets share the default and opt out with
`service.WithConvertWrongLengthToUN(false)`, `client.WithConvertWrongLengthToUN(false)`
or `server.WithConvertWrongLengthToUN(false)`; DIMSE command sets stay strict.

The writer rejects converted UN before writing any bytes, naming the tag, original
VR and length; replace or repair the element (for example with a correctly typed
value or a plain `element.NewUnknown`) before writing. Ordinary UN is written
unchanged. AT values must have a length divisible by 4, and Study Description
(0008,1030) / Series Description (0008,103E) are written as LO even when the source
element carries PN, without mutating the element or its bytes.

## Logging

Logging is opt-in. go-dicom never reads or replaces `slog.Default()`:

```go
handler := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})
if err := logging.Configure(logging.Config{Handler: handler}); err != nil {
	log.Fatal(err)
}
defer logging.Disable()
```

Records carry operational metadata only; datasets, PDU payloads, Pixel Data and
patient attributes are excluded. See the [package documentation](pkg/logging)
for the full contract.

## Package Layout

```
pkg/dicom/       core types, parser, writer, dataset, transfer syntax, charset,
                 anonymizer
pkg/imaging/     pixel data, LUTs, color conversion, rendering, geometry,
                 reconstruction, transcoding, codecs
pkg/media/       DICOMDIR directories and record models, filesystem workflows,
                 file scanner
pkg/network/     PDU, DIMSE, association, client/SCP server, services,
                 transport, observability, status codes
pkg/io/          buffers, endian handling, range-backed readers
pkg/printing/    Basic Print (Film Session, Film Box, Image Box, printer status)
pkg/sr/          structured reporting
pkg/logging/     optional process-wide logger
cmd/             dicominfo, dicomdump, dicom2json
examples/        runnable examples
tools/           dictionary/UID/code generators
```

## Performance

Hot paths avoid per-element, per-pixel and per-PDU allocations: the parser reads
element values directly into their final buffers, dataset walks and writer
headers reuse scratch space, imaging precalculates modality/VOI chains, and the
receive loop reuses PDU and reassembly buffers. Benchmark scope, historical
snapshots and result provenance are in [docs/BENCHMARKS.md](docs/BENCHMARKS.md).

```bash
go test -bench='.' -benchmem -run='^$' ./pkg/dicom/... ./pkg/io/... ./pkg/imaging/...
```

## Development

Prerequisites: Go 1.27+ and [golangci-lint](https://golangci-lint.run/).

```bash
go build ./...
go test ./cmd/... ./pkg/... ./tools/...
go test -race ./cmd/... ./pkg/... ./tools/...
golangci-lint run
go vet ./...
```

`examples/` holds runnable samples, not tested packages: CI builds them with
`go build ./...` and runs no tests for them.

Keep temporary build and test artifacts under the gitignored `.cache/`
directory, with the exception of the module cache. Generated tag, UID and
dictionary tables are produced by

```bash
go run ./tools/generate_dicom \
  -standard "tools/data/2026b/DICOM Dictionary.xml" \
  -private "tools/data/2026b/Private Dictionary.xml" \
  -supplement tools/data/2026d/Supplement.xml \
  -root .
```

Update the generator and its inputs rather than editing generated files by hand. See
[AGENTS.md](AGENTS.md) for repository conventions and
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for extension points.

## Relationship to fo-dicom (C#)

go-dicom shares DICOM concepts with fo-dicom and interoperates with it, while
its APIs, internals and behavior follow Go idioms and may differ. DICOM concepts
map to Go types (Tag, VR, Dictionary, Element, Dataset, Reader, Writer,
networking, codecs); the two libraries are not API-compatible ports.

## Resources

- [DICOM Standard](https://www.dicomstandard.org/)
- [fo-dicom](https://github.com/fo-dicom/fo-dicom)
- [DICOM Library](https://dicomlibrary.com/) — sample images

## License

MIT — see [LICENSE](LICENSE). Contributions are welcome: follow Go idioms, add
tests for new behavior, and keep changes focused. Thanks to the fo-dicom
contributors for a useful reference implementation and interoperability
counterpart.
