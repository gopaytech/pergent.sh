.PHONY: build test vet clean web

build:
	go build -o bin/pergent-sh ./cmd/pergent-sh

# Builds the dashboard into internal/web/dist, which `build` embeds. Only
# dist/.keep is tracked, so this leaves the work tree clean.
web:
	cd web && npm ci && npm run build

test:
	go test ./...

vet:
	go vet ./...

clean:
	rm -rf bin/

.PHONY: readme
readme:
	helm-docs -c ./charts/pergent-sh

.PHONY: helm.create.releases
helm.create.releases:
	helm package charts/pergent-sh --destination charts/releases
	helm repo index charts/releases

# Generates the Substrate API stubs from the copied proto. It needs `protoc` on
# the PATH. The committed files were made with protoc 36.2 (the header says
# v7.36.2). The two Go plugins are installed into ./bin at fixed versions, so a
# second run gives the same files.
.PHONY: substrate-proto
substrate-proto:
	GOBIN=$(CURDIR)/bin go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6
	GOBIN=$(CURDIR)/bin go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.5.1
	PATH=$(CURDIR)/bin:$$PATH protoc \
		-I internal/substrate/proto \
		--go_out=internal/substrate/ateapi --go_opt=paths=source_relative \
		--go_opt=Mateapi.proto=github.com/gopaytech/pergent.sh/internal/substrate/ateapi \
		--go-grpc_out=internal/substrate/ateapi --go-grpc_opt=paths=source_relative \
		--go-grpc_opt=Mateapi.proto=github.com/gopaytech/pergent.sh/internal/substrate/ateapi \
		ateapi.proto
