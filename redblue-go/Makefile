PYTHON ?= python3
ADDR ?= :8080

.PHONY: help demo demo-bank demo-tpcw bench build build-webui webui clean \
        docker-demo docker-bank docker-tpcw docker-clean

help:
	@echo "Targets:"
	@echo "  make demo            # build + run both scenarios (bank + tpcw)"
	@echo "  make demo-bank       # build + run bank scenario"
	@echo "  make demo-tpcw       # build + run TPC-W scenario"
	@echo "  make bench           # run throughput benchmark"
	@echo "  make build           # build binary to ./server/bin/redblue"
	@echo "  make webui           # build + launch web UI on http://localhost:8080"
	@echo "  make webui ADDR=:9000 # launch web UI on custom address/port"
	@echo ""
	@echo "  make docker-demo     # docker: run all scenarios"
	@echo "  make docker-bank     # docker: run bank only"
	@echo "  make docker-tpcw     # docker: run TPC-W only"
	@echo "  make docker-clean    # docker: tear down"
	@echo ""
	@echo "  Python demo (no Go required):"
	@echo "    cd demo && $(PYTHON) main.py [bank|tpcw|all]"

# ── Local (no Docker) ─────────────────────────────────────────────────────────

demo: build
	./server/bin/redblue all

demo-bank: build
	./server/bin/redblue bank

demo-tpcw: build
	./server/bin/redblue tpcw

bench: build
	cd server && go run ./cmd/bench

build:
	cd server && go build -o ./bin/redblue ./cmd/redblue

build-webui:
	cd server && go build -o ./bin/webui ./cmd/webui

webui: build-webui
	./server/bin/webui --addr $(ADDR)

clean:
	rm -f ./server/bin/redblue

# ── Docker ────────────────────────────────────────────────────────────────────

docker-demo:
	docker-compose --profile demo up --build

docker-bank:
	docker-compose --profile bank up --build

docker-tpcw:
	docker-compose --profile tpcw up --build

docker-clean:
	docker-compose --profile all down
