GO ?= $(shell command -v go || echo $(HOME)/sdk/go/bin/go)
VERSION ?= 0.2.0-dev
.PHONY: release packages test
release:
	for a in amd64 arm64; do CGO_ENABLED=0 GOARCH=$$a $(GO) build -trimpath -ldflags '-s -w -X main.version=$(VERSION)' -o dist/junk-db-linux-$$a . || exit 1; done
	cp deploy/install.sh deploy/junk-db.service dist/
packages: release
	mkdir -p dist/packages
	for a in amd64 arm64; do tar -czf dist/packages/junk-db-linux-$$a.tar.gz -C dist junk-db-linux-$$a install.sh junk-db.service || exit 1; done
	cp deploy/get.sh dist/packages/
	cd dist/packages && sha256sum *.tar.gz > SHA256SUMS
# Testy awarii wymagają JDB_PG_BIN (katalog programów PostgreSQL 18).
test:
	$(GO) vet ./... && $(GO) test -count=1 ./...
