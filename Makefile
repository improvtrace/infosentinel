# InfoSentinel Makefile - build entry point (the real logic lives in the hack/ scripts)
#
# Artifact locations:
#   artifacts/           Build artifacts (artifacts/bin/infosentinel, artifacts/dist/*.tar.gz)
#   frontend/dist/       Frontend build artifacts (input for go:embed, committed with the repo)
#   .tests/              Runtime dependencies and outputs (database, logs, dedup state, artifact space, coverage);
#                        make clean does not remove it
#
# Deployment: paths are decided by config.yaml (see hack/deploy/install.sh);
# a systemd deployment defaults to $PREFIX/{bin,config,.tests}, see hack/deploy/

BINARY   := infosentinel
BIN_DIR  := artifacts/bin
PKG      := ./backend/cmd/infosentinel
COVERAGE := .tests/out/coverage.out

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
export VERSION

.DEFAULT_GOAL := help
.PHONY: frontend wire build run serve migrate migrate-diff test cover check vet fmt tidy gen package clean help

frontend: ## Build the frontend SPA (npm ci + vite build → frontend/dist)
	@cd frontend && npm ci --no-audit --no-fund && npm run build

wire: ## Generate the wire dependency-injection code (wire.go → wire_gen.go; run after changing dependencies)
	@bash hack/wire.sh

gen: ## 生成 ent ORM 代码(hack/gen.sh;含 sql/versioned-migration 特性)
	@bash hack/gen.sh

migrate-diff: ## 生成版本化迁移文件:schema 变更后执行,NAME=迁移描述(默认 changes)
	@bash hack/migrate-diff.sh "$(NAME)"

build: ## 编译到 artifacts/bin/infosentinel(需 frontend/dist 已存在;版本号注入)
	@if [ ! -f frontend/dist/index.html ]; then \
		echo "frontend/dist 缺失:先执行 make frontend(需要 Node.js)"; exit 1; \
	fi
	@bash hack/build.sh

run: build ## 立即执行一轮(自动先编译;传参见 ARGS='-c other.yaml')
	$(BIN_DIR)/$(BINARY) $(ARGS) run

serve: build ## 常驻调度运行(自动先编译;传参见 ARGS='-c other.yaml')
	$(BIN_DIR)/$(BINARY) $(ARGS) serve

migrate: build ## 初始化/升级数据库;内置默认配置随迁移写入后退出
	$(BIN_DIR)/$(BINARY) $(ARGS) migrate

package: ## 一键打包:前端+后端 → artifacts/dist/infosentinel-<ver>-<os>-<arch>.tar.gz(含安装/卸载脚本)
	@bash hack/package.sh

test: ## 运行全部单元测试(含竞态检测)
	@bash hack/test.sh

cover: ## 单元测试并统计覆盖率(报告写入 .tests/out/coverage.out)
	@mkdir -p $(dir $(COVERAGE))
	go test -coverprofile=$(COVERAGE) ./...
	go tool cover -func=$(COVERAGE) | tail -n 1

check: vet test build ## 提交前完整校验(vet + test + build)

vet: ## go vet 静态检查
	go vet ./...

fmt: ## gofmt 格式化并简化
	gofmt -s -w .

tidy: ## 整理 go.mod / go.sum 依赖
	go mod tidy

clean: ## 清理编译产物与安装包 artifacts/(保留 .tests/ 运行数据)
	rm -rf artifacts

help: ## 显示本帮助
	@echo "InfoSentinel 构建命令(版本:$(VERSION))"
	@awk 'BEGIN {FS = ":.*?## "} /^[a-zA-Z_-]+:.*?## / {printf "  \033[36m%-9s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)
