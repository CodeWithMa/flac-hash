BINARIES := ./cmd/flac-hash ./cmd/flac-hashd

# Licences that may be linked into a GPL-2.0-only program. go-licenses reports
# GPL-2.0 for both -only and -or-later. MPL-2.0 is compatible through its
# Secondary Licence clause. GPL-3.0, LGPL-3.0 and Apache-2.0 are not.
ALLOWED_LICENSES := MIT,BSD-2-Clause,BSD-3-Clause,ISC,0BSD,Unlicense,CC0-1.0,Zlib,BSL-1.0,MPL-2.0,LGPL-2.1,GPL-2.0

.PHONY: check build test lint licenses comments

check: build test lint licenses comments

build:
	go build -o bin/ $(BINARIES)

test:
	./scripts/with-postgres.sh go test ./...

lint:
	golangci-lint run ./...

licenses:
	go-licenses check --allowed_licenses=$(ALLOWED_LICENSES) $(BINARIES)
	go-licenses report $(BINARIES)

comments:
	go run ./internal/tools/commentcheck
