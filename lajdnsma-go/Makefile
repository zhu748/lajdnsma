GO ?= go
PYTHON_UI_DIR ?= ../app/templates

.PHONY: ui build test vet fmt run clean

ui: ## 从 Python 项目同步已构建的控制台静态资源
	rm -rf internal/web/templates && mkdir -p internal/web/templates
	cp -r $(PYTHON_UI_DIR)/index.html $(PYTHON_UI_DIR)/assets internal/web/templates/

fmt:
	$(GO) fmt ./...

vet:
	$(GO) vet ./...

test:
	$(GO) test ./...

build:
	$(GO) build -trimpath -ldflags "-s -w" -o bin/hajimi ./cmd/hajimi

# Python / Go 差分验证（需要仓库根目录的 .venv 与 bin/hajimi）。
difftest: build
	python3 tools/difftest/harness.py


run: build
	./bin/hajimi

clean:
	rm -rf bin
