NAME = gus-proxy
PKG = github.com/wrfly/$(NAME)/cmd
BIN = bin
IMAGE := wrfly/$(NAME)

VERSION := $(shell cat VERSION)
COMMITID := $(shell git rev-parse --short HEAD)
BUILDAT := $(shell date +%Y-%m-%d)

CTIMEVAR = -X main.CommitID=$(COMMITID) \
	-X main.Version=$(VERSION) \
	-X main.BuildAt=$(BUILDAT)
GO_LDFLAGS = -ldflags "-s -w $(CTIMEVAR)" -tags netgo

export GO111MODULE=on

.PHONY: bin
bin:
	mkdir -p bin

.PHONY: build
build: bin
	go build $(GO_LDFLAGS) -o $(BIN)/$(NAME) $(PKG)

.PHONY: test
test:
	go test -race -cover -v ./...

.PHONY: dev
dev: build
	./$(BIN)/$(NAME) -f proxyhosts_test.txt -d

.PHONY: curl
curl:
	for i in `seq 9`;do \
		curl --proxy http://localhost:8080 http://ip.kfd.me ; \
	done

.PHONY: release
release: bin
	GOOS=linux GOARCH=amd64 go build $(GO_LDFLAGS) -o $(BIN)/$(NAME)_linux_amd64 $(PKG)
	GOOS=linux GOARCH=arm64 go build $(GO_LDFLAGS) -o $(BIN)/$(NAME)_linux_arm64 $(PKG)
	GOOS=darwin GOARCH=amd64 go build $(GO_LDFLAGS) -o $(BIN)/$(NAME)_darwin_amd64 $(PKG)
	GOOS=darwin GOARCH=arm64 go build $(GO_LDFLAGS) -o $(BIN)/$(NAME)_darwin_arm64 $(PKG)
	tar -C $(BIN) -czf $(BIN)/$(NAME)_linux_amd64.tgz $(NAME)_linux_amd64
	tar -C $(BIN) -czf $(BIN)/$(NAME)_linux_arm64.tgz $(NAME)_linux_arm64
	tar -C $(BIN) -czf $(BIN)/$(NAME)_darwin_amd64.tgz $(NAME)_darwin_amd64
	tar -C $(BIN) -czf $(BIN)/$(NAME)_darwin_arm64.tgz $(NAME)_darwin_arm64

.PHONY: image
image:
	docker build -t $(IMAGE) .

.PHONY: push-image
push-image:
	docker push $(IMAGE)

.PHONY: push-develop
push-develop:
	docker tag $(IMAGE) $(IMAGE):develop
	docker push $(IMAGE):develop

.PHONY: push-tag
push-tag:
	docker tag $(IMAGE) $(IMAGE):$(VERSION)
	docker push $(IMAGE):$(VERSION)
