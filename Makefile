GO ?= $(shell command -v go || echo $(HOME)/sdk/go/bin/go)
VERSION ?= 0.5.5-dev
.PHONY: release packages test
release:
	for a in amd64 arm64; do CGO_ENABLED=0 GOARCH=$$a $(GO) build -trimpath -ldflags '-s -w -X main.version=$(VERSION)' -o dist/junk-db-linux-$$a . || exit 1; done
	cp deploy/install.sh deploy/junk-db.service deploy/junk-db-update.service deploy/junk-db-update.path dist/
packages: release
	mkdir -p dist/packages
	for a in amd64 arm64; do tar -czf dist/packages/junk-db-linux-$$a.tar.gz -C dist junk-db-linux-$$a install.sh junk-db.service junk-db-update.service junk-db-update.path || exit 1; done
	cp deploy/get.sh deploy/connect.sh internal/node/web/docs/junkdb.php internal/node/web/docs/junkdb.mjs dist/packages/
	for t in linux/amd64 linux/arm64 darwin/arm64 darwin/amd64 windows/amd64; do o=$${t%/*}; a=$${t#*/}; x=; [ $$o != windows ] || x=.exe; CGO_ENABLED=0 GOOS=$$o GOARCH=$$a $(GO) build -trimpath -ldflags '-s -w -X main.version=$(VERSION)' -o dist/packages/junk-db-connect-$$o-$$a$$x ./cmd/junk-db-connect || exit 1; done
	cd dist/packages && echo "$(VERSION)" > VERSION && sha256sum VERSION *.tar.gz junk-db-connect-* junkdb.php junkdb.mjs > SHA256SUMS
# Testy awarii wymagają JDB_PG_BIN (katalog programów PostgreSQL 18).
test:
	$(GO) vet ./... && $(GO) test -count=1 ./...
