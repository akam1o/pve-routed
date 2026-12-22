BIN_DIR ?= bin

.PHONY: build test vet deb clean

build:
	mkdir -p $(BIN_DIR)
	go build -o $(BIN_DIR)/pve-routed ./cmd/pve-routed
	go build -o $(BIN_DIR)/pve-routedctl ./cmd/pve-routedctl

test:
	go test ./...

vet:
	go vet ./...

deb:
	bash packaging/deb/build.sh

clean:
	rm -rf $(BIN_DIR)
