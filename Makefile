# dbdiff2 构建脚本：编译 CLI(sdi) + 前端 + GUI，最后打开应用
#
# 常用命令：
#   make            # 编译全部，然后打开 GUI
#   make build      # 只编译，不打开
#   make open       # 编译全部，然后打开 GUI（同 make）
#   make cli        # 只编译 sdi
#   make frontend   # 只编译前端 dist
#   make gui        # 只编译 GUI 可执行文件
#   make bindings   # 重新生成前端 TypeScript 绑定（改动 Service 方法后执行）
#   make clean      # 清理编译产物

SHELL := /bin/bash
.SHELLFLAGS := -eu -o pipefail -c

ROOT        := $(CURDIR)
CLI_SRC     := ./sync_diff_inspector/
CLI_BIN     := $(ROOT)/gui/bin/sdi
GUI_DIR     := $(ROOT)/gui
GUI_SRC     := .
GUI_BIN     := $(GUI_DIR)/bin/dbdiff-gui
FRONTEND    := $(GUI_DIR)/frontend

# 旧 pingcap/tidb 依赖在 Go 1.23+ 需要关闭 linkname 检查；
# Go 1.22 及更早版本的链接器没有 -checklinkname 参数，加上会直接报错
GO_MAJOR_MINOR := $(shell go env GOVERSION 2>/dev/null | awk -F'[^0-9]+' '{print $$2, $$3}')
CHECKLINKNAME_OK := $(shell echo "$(GO_MAJOR_MINOR)" | awk '{print ($$1 > 1 || ($$1 == 1 && $$2 >= 23)) ? "yes" : "no"}')
ifeq ($(CHECKLINKNAME_OK),yes)
CLI_LDFLAGS := -checklinkname=0 -w -s
else
CLI_LDFLAGS := -w -s
endif
# GUI 按 Wails 生产参数编译
GUI_LDFLAGS := -w -s
GUI_TAGS    := production

# 前端包管理器：优先 bun，其次 npm
PKG_MANAGER ?= $(shell command -v bun >/dev/null 2>&1 && echo bun || echo npm)

# wails3 可能在 PATH 上，也可能只装在 ~/go/bin
WAILS3      ?= $(shell command -v wails3 2>/dev/null || ls $(HOME)/go/bin/wails3 2>/dev/null)

.DEFAULT_GOAL := open

.PHONY: all build open run cli frontend gui bindings clean

all: build

build: cli frontend gui
	@echo "编译完成：$(CLI_BIN) $(GUI_BIN)"

# 编译完成后打开 GUI
open: build
	@echo "启动 GUI：$(GUI_BIN)"
	@$(GUI_BIN)

run: open

cli:
	@echo ">> 编译 sdi"
	@mkdir -p $(dir $(CLI_BIN))
	@cd $(ROOT) && go build -ldflags="$(CLI_LDFLAGS)" -o $(CLI_BIN) $(CLI_SRC)

frontend:
	@echo ">> 编译前端 ($(PKG_MANAGER))"
	@cd $(FRONTEND) && { [ -d node_modules ] || $(PKG_MANAGER) install; }
	@cd $(FRONTEND) && $(PKG_MANAGER) run build

gui:
	@echo ">> 编译 GUI"
	@mkdir -p $(dir $(GUI_BIN))
	@cd $(GUI_DIR) && CGO_ENABLED=1 go build -tags $(GUI_TAGS) -trimpath -buildvcs=false \
		-ldflags="$(GUI_LDFLAGS)" -o $(GUI_BIN) $(GUI_SRC)

# 改动 ConfigService 的导出方法后，需要重新生成前端绑定
bindings:
	@test -n "$(WAILS3)" || { echo "wails3 未找到，跳过绑定生成"; exit 0; }
	@cd $(GUI_DIR) && $(WAILS3) generate bindings -ts -clean=true

clean:
	@rm -f $(CLI_BIN) $(GUI_BIN)
	@rm -rf $(FRONTEND)/dist
	@echo "已清理编译产物"
