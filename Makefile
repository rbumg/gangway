# Image URL to use for the docker-build / docker-push targets.
IMG ?= ghcr.io/rbumg/gangway:latest

# Pinned tool versions.
CONTROLLER_GEN_VERSION ?= v0.21.0
GOLANGCI_LINT_VERSION ?= v2.6.1

GOBIN ?= $(shell go env GOPATH)/bin

.PHONY: all
all: build

##@ Development

.PHONY: manifests
manifests: ## Generate CRD, RBAC, and webhook manifests. NOTE: config/webhook/manifests.yaml carries hand-maintained fields (service ref, objectSelector, cert annotation); re-apply them after regenerating.
	go run sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_GEN_VERSION) \
		crd rbac:roleName=gangway-manager webhook paths=./... \
		output:crd:dir=config/crd output:rbac:dir=config/rbac output:webhook:dir=config/webhook

.PHONY: generate
generate: ## Generate DeepCopy methods.
	go run sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_GEN_VERSION) \
		object paths=./api/...

.PHONY: fmt
fmt: ## Run gofmt.
	gofmt -w .

.PHONY: vet
vet: ## Run go vet.
	go vet ./...

.PHONY: lint
lint: ## Run golangci-lint.
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run ./...

.PHONY: test
test: ## Run unit tests.
	go test -race -count=1 ./...

##@ Build

.PHONY: build
build: ## Build the manager binary.
	go build -o bin/manager ./cmd

.PHONY: run
run: ## Run the controller against ~/.kube/config, webhook disabled (no certs).
	go run ./cmd --enable-webhook=false

.PHONY: docker-build
docker-build: ## Build the container image.
	docker build -t $(IMG) .

.PHONY: docker-push
docker-push: ## Push the container image.
	docker push $(IMG)

##@ Deployment

.PHONY: install
install: ## Install the CRD into the current cluster.
	kubectl apply -f config/crd

.PHONY: uninstall
uninstall: ## Remove the CRD from the current cluster.
	kubectl delete -f config/crd

.PHONY: deploy
deploy: ## Deploy the controller, RBAC, and webhook into the current cluster.
	kubectl apply -f config/crd
	kubectl apply -f config/manager/manager.yaml
	kubectl apply -f config/rbac
	kubectl apply -f config/webhook/service.yaml
	kubectl apply -f config/webhook/manifests.yaml

.PHONY: undeploy
undeploy: ## Remove the controller from the current cluster.
	kubectl delete -f config/webhook/manifests.yaml --ignore-not-found
	kubectl delete -f config/webhook/service.yaml --ignore-not-found
	kubectl delete -f config/rbac --ignore-not-found
	kubectl delete -f config/manager/manager.yaml --ignore-not-found
	kubectl delete -f config/crd --ignore-not-found

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "Usage: make \033[36m<target>\033[0m\n"} /^[a-zA-Z_-]+:.*?##/ { printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) }' $(MAKEFILE_LIST)
