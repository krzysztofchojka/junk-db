GO ?= $(shell command -v go || echo $(HOME)/sdk/go/bin/go)
VERSION ?= 0.1.0
.PHONY: release test
release:
	for a in amd64 arm64; do CGO_ENABLED=0 GOARCH=$$a $(GO) build -trimpath -ldflags '-s -w -X main.version=$(VERSION)' -o dist/junk-db-linux-$$a . || exit 1; done
	cp deploy/install.sh deploy/junk-db.service dist/
# Testy awarii wymagają JDB_PG_BIN (katalog programów PostgreSQL 18).
test:
	$(GO) vet ./... && $(GO) test -count=1 ./...
