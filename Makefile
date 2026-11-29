.PHONY: build run tidy test test-lifecycle dev docker clean manage update uninstall version

APP_NAME=shortlink
BUILD_DIR=./build

build:
	mkdir -p $(BUILD_DIR)
	go build -buildvcs=false -o $(BUILD_DIR)/$(APP_NAME) ./cmd/server

run:
	go run ./cmd/server

tidy:
	go mod tidy

dev:
	@if [ ! -f .env ]; then echo "缺少 .env，请先运行 ./deploy.sh 初始化配置"; exit 1; fi
	docker compose -f docker-compose.yml up --build

clean:
	rm -rf $(BUILD_DIR)

test:
	go test ./...
	$(MAKE) test-lifecycle
	PYTHONDONTWRITEBYTECODE=1 python3 tests/test_deploy_docker.py -v

test-lifecycle:
	PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s tests -p 'test_lifecycle*.py' -v

manage:
	bash manage.sh

update:
	bash update.sh

uninstall:
	bash uninstall.sh

version:
	@cat VERSION
