.PHONY: demo up down restart logs seed build run open help

COMPOSE ?= docker compose

help:
	@echo "Targets:"
	@echo "  make demo     - build & start Redis + app, seed GROWTH inventory, print URLs"
	@echo "  make up       - docker compose up -d --build"
	@echo "  make down     - docker compose down"
	@echo "  make restart  - down && up"
	@echo "  make logs     - follow container logs"
	@echo "  make seed     - SET fund:inv:GROWTH (scaled 1e7 units)"
	@echo "  make build    - local go build to bin/poc-redis"
	@echo "  make run      - go run . (expects Redis on localhost:6379)"
	@echo "  make open     - open demo UI in browser (macOS)"

demo: up seed
	@echo ""
	@echo "  Demo UI: http://localhost:8080/"
	@echo "  Health:  http://localhost:8080/health"
	@echo ""

up:
	$(COMPOSE) up -d --build

down:
	$(COMPOSE) down

restart: down up

logs:
	$(COMPOSE) logs -f

# 1_000_000.0000 units in scaled integer form (×10_000)
seed:
	$(COMPOSE) exec -T redis redis-cli SET fund:inv:GROWTH 10000000000

build:
	mkdir -p bin
	go build -o bin/poc-redis .

run:
	go run .

open:
	@command -v open >/dev/null 2>&1 && open http://localhost:8080/ || true
