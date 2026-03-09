PYTHON ?= python3
ADDR ?= :8080

.PHONY: help build-webui webui clean

help:
	@echo "Targets:"
	@echo "  make webui           # build + launch web UI on http://localhost:8080"
	@echo "  make webui ADDR=:9000 # launch web UI on custom address/port"
	@echo "  make clean           # remove built binaries"

# ── Web UI ───────────────────────────────────────────────────────────────────

build-webui:
	cd server && go build -o ./bin/webui ./cmd/webui

webui: build-webui
	./server/bin/webui --addr $(ADDR)

clean:
	rm -f ./server/bin/webui
