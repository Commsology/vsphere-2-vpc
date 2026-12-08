READER := internal/moves/embed/v2v-reader
AGENT := internal/moves/embed/v2v-agent
GUEST := internal/moves/embed/v2v-guest-linux
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

.PHONY: test vet build reader agent guest guest-embed guesttrack-object v2vd v2v-linux web bundle tf-test

test:
	go test -timeout 20m ./...

vet:
	go vet ./...
	GOOS=windows GOARCH=amd64 go vet ./cmd/v2v-guest/... ./internal/guestwin/...

# The worker runs Linux on amd64. v2v embeds this binary, so it is built first.
reader:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o $(READER) ./cmd/v2v-reader

# The copy agent runs on a bare metal target server, which is Linux on amd64. v2v embeds it beside the reader.
agent:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o $(AGENT) ./cmd/v2v-agent

# The in-guest warm-move agent: one static file each for Linux and Windows. The tool appends each move's settings to a copy.
guest:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o bin/v2v-guest-linux-amd64 ./cmd/v2v-guest
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -o bin/v2v-guest-windows-amd64.exe ./cmd/v2v-guest

# v2vd and v2v embed the same file, so an agent move can put it on a Classic server.
guest-embed:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o $(GUEST) ./cmd/v2v-guest

# The agent's eBPF change tracker (section 4.1 of the warm-agent spec). Needs a clang that has the bpf target (on a Mac:
# `brew install llvm`, then CLANG=/opt/homebrew/opt/llvm/bin/clang) and no bpftool. The object and the hash of its source are
# committed, so `make build` needs no C compiler; a test fails when the source changes and the object is not rebuilt.
CLANG ?= clang
GUESTTRACK := internal/guesttrack
guesttrack-object:
	$(CLANG) -O2 -g -target bpfel -D__TARGET_ARCH_x86 -Wall \
		-ffile-prefix-map=$(CURDIR)=/src -ffile-prefix-map=$$(go env GOMODCACHE)=/gomod \
		-I$$(go list -m -f '{{.Dir}}' github.com/cilium/ebpf)/examples/headers \
		-c $(GUESTTRACK)/bpf/trk.bpf.c -o $(GUESTTRACK)/trk.o
	cat $(GUESTTRACK)/bpf/trk.bpf.c $(GUESTTRACK)/bpf/vmlinux_min.h | shasum -a 256 | cut -d' ' -f1 > $(GUESTTRACK)/trk.o.sha256

# v2vd runs on the control VSI, which is Linux on amd64. It embeds the reader like v2v, so the reader is built first;
# without it the server carries the placeholder and refuses every move with reader-not-embedded.
v2vd: reader agent guest-embed
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o bin/v2vd-linux-amd64 ./cmd/v2vd

# The same command line for the control VSI, for work on its moves with `sudo -u v2vd v2v --local --data-dir /var/lib/v2vd`.
v2v-linux: reader agent guest-embed
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o bin/v2v-linux-amd64 ./cmd/v2v

# The web interface is built from web/ and its build is committed in web/dist, which v2vd embeds. `make build` does not
# call this, so a Go-only build needs no Node. Run it after any change in web/, and commit web/dist.
web:
	cd web && npm ci && npm run build

build: reader agent guest guest-embed v2vd v2v-linux
	go build ./...
	go build -o bin/v2v ./cmd/v2v

# One archive for a control VSI with no internet access: see docs/guide/install-without-internet.md.
bundle: v2vd v2v-linux
	tools/bundle.sh bin/v2v-bundle-$(VERSION).tar.gz

# Checks the Terraform module with a mocked provider. It needs Terraform and no IBM Cloud account, so `make test` does not run it.
tf-test:
	cd deploy/terraform && terraform init -backend=false && terraform validate && terraform test
