GO_MODULES := agent-bus front-door chat-gateway
PYTHON := python3

.PHONY: fmt fmt-check test vet build check python-check rust-check install-python dev-up dev-down

fmt:
	@set -eu; for dir in $(GO_MODULES); do (cd $$dir && gofmt -w *.go); done

fmt-check:
	@set -eu; files="$$(find $(GO_MODULES) -name '*.go' -type f)"; \
	unformatted="$$(gofmt -l $$files)"; \
	if [ -n "$$unformatted" ]; then echo "Run make fmt on:"; echo "$$unformatted"; exit 1; fi

test:
	@set -eu; for dir in $(GO_MODULES); do echo "==> go test ./... ($$dir)"; (cd $$dir && go test ./...); done

vet:
	@set -eu; for dir in $(GO_MODULES); do echo "==> go vet ./... ($$dir)"; (cd $$dir && go vet ./...); done

build:
	@set -eu; for dir in $(GO_MODULES); do echo "==> go build ./... ($$dir)"; (cd $$dir && go build ./...); done

python-check:
	$(PYTHON) -m compileall -q deepseek-worker scripts

install-python:
	$(PYTHON) -m pip install -r deepseek-worker/requirements.txt

rust-check:
	cd gemini-worker && cargo test

check: test vet build python-check rust-check

dev-up:
	bash scripts/dev-up.sh

dev-down:
	bash scripts/dev-down.sh
