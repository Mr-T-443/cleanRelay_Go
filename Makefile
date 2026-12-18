BIN := cleanrelay
PKG := ./cmd/cleanrelay
WEB_DIR := web
WEB_DIST := internal/webui/dist
GO := $(shell command -v go 2>/dev/null)
NPM := $(shell command -v npm 2>/dev/null)
LIZARD := $(shell command -v lizard 2>/dev/null)
SCCACHE := $(shell command -v sccache 2>/dev/null)
CCACHE := $(shell command -v ccache 2>/dev/null)
PREFIX ?= $(HOME)/.local/bin
export GOCACHE ?= $(HOME)/.cache/go-build
export GOMODCACHE ?= $(shell $(GO) env GOMODCACHE 2>/dev/null)

ifneq ($(SCCACHE),)
CGO_CC := $(SCCACHE) gcc
else ifneq ($(CCACHE),)
CGO_CC := $(CCACHE) gcc
else
CGO_CC := gcc
endif

ifeq ($(GO),)
$(error "go toolchain not found in PATH — install Go 1.24+ before building")
endif

.PHONY: run debug release native cross-build kill download install uninstall test fuzz bench bench-save stress stress-lowmem profile perf-stat pgo pgo-release pgo-native perf-check clean clean-all audit web web-install web-check web-dev

web-install:
ifeq ($(NPM),)
	$(error "npm not found in PATH — Node.js/npm is required at build time to compile web/")
endif
	@cd $(WEB_DIR) && if [ -f package-lock.json ]; then $(NPM) ci; else $(NPM) install; fi

web-check:
	@cd $(WEB_DIR) && $(NPM) run typecheck

web:
ifeq ($(NPM),)
	$(error "npm not found in PATH — Node.js/npm is required at build time to compile web/")
endif
	@if [ ! -d "$(WEB_DIR)/node_modules" ]; then $(MAKE) web-install; fi
	@cd $(WEB_DIR) && $(NPM) run build

web-dev:
	@cd $(WEB_DIR) && $(NPM) run dev

$(WEB_DIST)/index.html:
	@$(MAKE) web

run: release
	./$(BIN)

debug: $(WEB_DIST)/index.html
	CC="$(CGO_CC)" CGO_ENABLED=1 $(GO) build -race -gcflags="all=-N -l" -o $(BIN) $(PKG)
	./$(BIN)

release: $(WEB_DIST)/index.html
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BIN) $(PKG)

native: $(WEB_DIST)/index.html
	@arch=$$(uname -m); \
	if [ "$$arch" = "aarch64" ] || [ "$$arch" = "arm64" ]; then \
		GOARM64=v8.0,crypto CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BIN) $(PKG); \
	elif [ "$$arch" = "x86_64" ]; then \
		GOAMD64=v3 CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BIN) $(PKG); \
	else \
		CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BIN) $(PKG); \
	fi

cross-build: $(WEB_DIST)/index.html
	@mkdir -p dist
	@printf '%s\n' \
		linux/amd64 linux/arm64 linux/arm linux/mipsle \
		windows/amd64 windows/arm64 \
		darwin/amd64 darwin/arm64 \
		freebsd/amd64 freebsd/arm64 \
		openbsd/amd64 android/arm64 | \
	xargs -P "$$(nproc 2>/dev/null || echo 4)" -I {} sh -c ' \
		target="{}"; os=$${target%/*}; arch=$${target#*/}; ext=""; \
		if [ "$$os" = "windows" ]; then ext=".exe"; fi; \
		echo "Building $$os/$$arch..."; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch "$(GO)" build -trimpath -ldflags="-s -w" -o "dist/$(BIN)-$$os-$$arch$$ext" "$(PKG)" || exit 255'
	@echo "All 12 cross-platform targets built in dist/"

kill:
	-pkill -x "$(BIN)" 2>/dev/null || true

download:
	$(GO) mod download && $(GO) mod tidy

install: release
	install -d $(PREFIX)
	install -m 0755 $(BIN) $(PREFIX)/$(BIN)
	@echo "Installed $(PREFIX)/$(BIN)"

uninstall:
	rm -f $(PREFIX)/$(BIN) $(BIN)
	rm -rf dist

test: $(WEB_DIST)/index.html
	$(GO) test -race -v ./...
	python3 -m unittest discover -s scripts
	cd $(WEB_DIR) && node --test test/*.mjs

clean:
	rm -rf $(BIN) $(BIN).exe dist profiles $(PKG)/default.pgo *.test *.out coverage.txt

clean-all: clean
	rm -rf $(WEB_DIST) $(WEB_DIR)/node_modules

audit:
ifeq ($(LIZARD),)
	$(error "lizard not found in PATH — install lizard to run complexity audit")
endif
	$(LIZARD) -C 10 -w -x "*/vendor/*" -x "*/dist/*" cmd/ internal/ scripts/
	$(GO) vet ./...
	@if [ -d "$(WEB_DIR)/node_modules" ]; then cd $(WEB_DIR) && $(NPM) run typecheck; fi

fuzz:
	$(GO) test -fuzz=FuzzParseINI -fuzztime=3s ./internal/config
	$(GO) test -fuzz=FuzzResolvePathJail -fuzztime=3s ./internal/config
	$(GO) test -fuzz=FuzzSanitizeFTS -fuzztime=3s ./internal/history
	$(GO) test -fuzz=FuzzShellQuote -fuzztime=3s ./internal/execx

bench:
	$(GO) test -run=^$$ -bench=. -benchmem -benchtime=500ms ./internal/...

bench-save:
	@mkdir -p profiles
	$(GO) test -run=^$$ -bench=. -benchmem -count=3 -benchtime=300ms ./internal/... | tee profiles/bench-latest.txt

stress:
	$(GO) run ./cmd/cr-bench -workers=8 -duration=1500ms

stress-lowmem:
	GOMAXPROCS=2 GOMEMLIMIT=96MiB $(GO) run ./cmd/cr-bench -workers=4 -duration=1500ms

perf-stat:
	@mkdir -p profiles
	$(GO) build -o profiles/cr-bench ./cmd/cr-bench
	perf stat -e cycles,instructions,branches,branch-misses,cache-references,cache-misses,L1-dcache-loads,L1-dcache-load-misses,context-switches,page-faults ./profiles/cr-bench -workers=8 -duration=1500ms
	@rm -f profiles/cr-bench

profile:
	@mkdir -p profiles
	$(GO) test -run=^$$ -bench=BenchmarkMCP -benchtime=1s -cpuprofile=profiles/mcp.cpu -memprofile=profiles/mcp.mem ./internal/mcpserver
	$(GO) test -run=^$$ -bench=BenchmarkFSReadDirect -benchtime=1s -cpuprofile=profiles/fs.cpu -memprofile=profiles/fs.mem ./internal/fsops
	$(GO) test -run=^$$ -bench=BenchmarkHistoryRecordAndSearch -benchtime=1s -cpuprofile=profiles/history.cpu -memprofile=profiles/history.mem ./internal/history
	$(GO) tool pprof -top -nodecount=15 profiles/mcp.cpu
	$(GO) tool pprof -top -alloc_space -nodecount=15 profiles/fs.mem

pgo:
	@mkdir -p profiles
	$(GO) test -run=^$$ -bench=BenchmarkMCP -benchtime=1s -cpuprofile=profiles/mcp.pgo ./internal/mcpserver
	$(GO) test -run=^$$ -bench=BenchmarkFSReadDirect -benchtime=1s -cpuprofile=profiles/fs.pgo ./internal/fsops
	$(GO) test -run=^$$ -bench=BenchmarkHistoryRecordAndSearch -benchtime=1s -cpuprofile=profiles/hist.pgo ./internal/history
	$(GO) run ./cmd/cr-bench -workers=8 -duration=750ms -cpuprofile=profiles/stress.pgo > /dev/null
	$(GO) tool pprof -proto profiles/mcp.pgo profiles/fs.pgo profiles/hist.pgo profiles/stress.pgo > $(PKG)/default.pgo
	@ls -lh $(PKG)/default.pgo

pgo-release: $(WEB_DIST)/index.html pgo
	CGO_ENABLED=0 $(GO) build -pgo=$(PKG)/default.pgo -trimpath -ldflags="-s -w" -o $(BIN) $(PKG)

pgo-native: $(WEB_DIST)/index.html pgo
	@arch=$$(uname -m); \
	if [ "$$arch" = "aarch64" ] || [ "$$arch" = "arm64" ]; then \
		GOARM64=v8.0,crypto CGO_ENABLED=0 $(GO) build -pgo=$(PKG)/default.pgo -trimpath -ldflags="-s -w" -o $(BIN) $(PKG); \
	elif [ "$$arch" = "x86_64" ]; then \
		GOAMD64=v3 CGO_ENABLED=0 $(GO) build -pgo=$(PKG)/default.pgo -trimpath -ldflags="-s -w" -o $(BIN) $(PKG); \
	else \
		CGO_ENABLED=0 $(GO) build -pgo=$(PKG)/default.pgo -trimpath -ldflags="-s -w" -o $(BIN) $(PKG); \
	fi

perf-check: audit bench stress
