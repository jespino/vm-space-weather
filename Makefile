# Runs the full space weather stack: exporter + VictoriaMetrics + Grafana,
# then backfills historical data once VictoriaMetrics is ready.

COMPOSE ?= $(shell docker compose version >/dev/null 2>&1 && echo "docker compose" || echo "docker-compose")
VM_URL  ?= http://localhost:8428
BIN     := spaceweather-exporter

.DEFAULT_GOAL := start

.PHONY: start up wait-vm backfill backfill-history backfill-local build check down logs clean

## start: bring the stack up and backfill history once VM is ready (default)
start: up wait-vm backfill
	@echo ""
	@echo "Stack is running:"
	@echo "  Grafana:          http://localhost:3000  (dashboard: Space Weather)"
	@echo "  VictoriaMetrics:  $(VM_URL)/vmui"
	@echo "  Exporter metrics: scraped internally from exporter:9464"

## up: build images and start all services in the background
up:
	$(COMPOSE) up -d --build

## wait-vm: block until VictoriaMetrics answers its health check
wait-vm:
	@echo "Waiting for VictoriaMetrics at $(VM_URL) ..."
	@i=0; until curl -sf $(VM_URL)/health >/dev/null 2>&1; do \
		i=$$((i+1)); \
		if [ $$i -eq 15 ]; then \
			echo "Still not ready after 30s — recreating the victoriametrics container (containers sometimes start detached from the compose network) ..."; \
			$(COMPOSE) up -d --force-recreate victoriametrics || true; \
		fi; \
		if [ $$i -ge 60 ]; then \
			echo "VictoriaMetrics not ready after 120s. Diagnostics:" >&2; \
			$(COMPOSE) ps >&2 || true; \
			$(COMPOSE) logs --tail 20 victoriametrics >&2 || true; \
			exit 1; \
		fi; \
		sleep 2; \
	done
	@echo "VictoriaMetrics is ready."

## backfill: import historical data using the exporter container
backfill:
	$(COMPOSE) run --rm exporter backfill -vm http://victoriametrics:8428

## backfill-history: import decades of archive history (GFZ/OMNI/NCEI); bound with FROM=YYYY-MM-DD
FROM ?= 1970-01-01
backfill-history:
	$(COMPOSE) run --rm exporter backfill -vm http://victoriametrics:8428 -sources history -from $(FROM)

## backfill-local: same, but with a locally built binary (needs Go)
backfill-local: build wait-vm
	./$(BIN) backfill -vm $(VM_URL)

## build: build the exporter binary locally
build:
	go build -o $(BIN) .

## check: gofmt + go vet
check:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "gofmt: files need formatting" >&2; exit 1; }
	go vet ./...

## down: stop the stack (data volumes are kept)
down:
	$(COMPOSE) down

## logs: follow logs from all services
logs:
	$(COMPOSE) logs -f

## clean: stop the stack, remove volumes and the local binary
clean:
	$(COMPOSE) down -v
	rm -f $(BIN)
