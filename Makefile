BIN_DIR ?= bin

.PHONY: build test vet clean

build:
	mkdir -p $(BIN_DIR)
	go build -o $(BIN_DIR)/pve-routed ./cmd/pve-routed
	go build -o $(BIN_DIR)/pve-routedctl ./cmd/pve-routedctl

test:
	go test ./...

vet:
	go vet ./...

clean:
	rm -rf $(BIN_DIR)
