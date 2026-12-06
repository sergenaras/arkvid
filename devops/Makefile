BINARY := arkvid
SRC_DIR := ../kodlar
BIN_DIR := ../bin
DIST_DIR := ../dist

.PHONY: build test clean build-all doctor

build:
	@mkdir -p $(BIN_DIR)
	cd $(SRC_DIR) && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(BIN_DIR)/$(BINARY) ./cmd/arkvid

test:
	cd $(SRC_DIR) && go test -v -count=1 ./...

build-all:
	@mkdir -p $(DIST_DIR)
	cd $(SRC_DIR) && CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o $(DIST_DIR)/$(BINARY)-darwin-arm64  ./cmd/arkvid
	cd $(SRC_DIR) && CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o $(DIST_DIR)/$(BINARY)-darwin-amd64  ./cmd/arkvid
	cd $(SRC_DIR) && CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o $(DIST_DIR)/$(BINARY)-linux-amd64   ./cmd/arkvid
	cd $(SRC_DIR) && CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o $(DIST_DIR)/$(BINARY)-linux-arm64   ./cmd/arkvid
	cd $(SRC_DIR) && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w -H=windowsgui" -o $(DIST_DIR)/$(BINARY)-windows-amd64.exe ./cmd/arkvid
	@ls -lh $(DIST_DIR)

doctor: build
	$(BIN_DIR)/$(BINARY) doctor

clean:
	rm -rf $(BIN_DIR) $(DIST_DIR)
