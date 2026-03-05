PYTHON ?= python3
OPS ?= 30
RED_RATIO ?= 0.3

.PHONY: help demo demo-bank demo-tpcw demo-bank-ratio demo-tpcw-ratio redblue redis redis-raft both clean

help:
	@echo "Targets:"
	@echo "  make demo       # run both minimal demos"
	@echo "  make demo-bank  # run paper-aligned bank demo"
	@echo "  make demo-tpcw  # run doCart/doBuyConfirm demo"
	@echo "  make demo-bank-ratio RED_RATIO=0.4 OPS=50"
	@echo "  make demo-tpcw-ratio RED_RATIO=0.2 OPS=50"
	@echo "  make redblue    # legacy Go server cluster"
	@echo "  make redis      # legacy Redis replication setup"

demo:
	$(PYTHON) -m demo.main all

demo-bank:
	$(PYTHON) -m demo.main bank

demo-tpcw:
	$(PYTHON) -m demo.main tpcw

demo-bank-ratio:
	$(PYTHON) -m demo.main bank --mode ratio --ops $(OPS) --red-ratio $(RED_RATIO)

demo-tpcw-ratio:
	$(PYTHON) -m demo.main tpcw --mode ratio --ops $(OPS) --red-ratio $(RED_RATIO)

redblue:
	cd server && GOOS=linux go build -o ./bin/redblue ./cmd/redblue
	server/bin/redblue 7380 &
	server/bin/redblue 7381 &
	sleep 1
	server/bin/redblue 127.0.0.1 7380 127.0.0.1 7381


redis:
	docker-compose --profile redis up

redis-raft:
	docker-compose --profile redis-raft up -d
	sleep 3
	redis-cli -p 6379 raft.cluster init
	redis-cli -p 6380 RAFT.CLUSTER JOIN redis-raft-master:6379
	redis-cli -p 6381 RAFT.CLUSTER JOIN redis-raft-master:6379


both:
	docker-compose --profile all up

clean:
	docker-compose --profile all down
	pkill -9 redblue
