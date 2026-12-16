TEST_DIR := $(CURDIR)/tmp/integration
TEST_BINARY := $(TEST_DIR)/trellis
TEST_DUMMY := $(TEST_DIR)/dummy
TEST_PROJECT := $(TEST_DUMMY)/trellis

# Trellis tag or branch to test with. Defaults to the latest release.
TRELLIS_VERSION ?= $(shell basename "$$(curl -fsSLI -o /dev/null -w '%{url_effective}' https://github.com/roots/trellis/releases/latest)")

.PHONY: build-test-binary
build-test-binary:
	go build -o "$(TEST_BINARY)" .

# Sets up a Trellis project, with Ansible, for the integration tests. Run it
# again to update the project.
.PHONY: test-setup
test-setup: build-test-binary
	mkdir -p "$(TEST_DUMMY)/site"
	git init --quiet "$(TEST_PROJECT)"
	git -C "$(TEST_PROJECT)" fetch --depth 1 https://github.com/roots/trellis.git "$(TRELLIS_VERSION)"
	git -C "$(TEST_PROJECT)" -c advice.detachedHead=false checkout FETCH_HEAD
	cd "$(TEST_PROJECT)" && "$(TEST_BINARY)" init
	cd "$(TEST_PROJECT)" && "$(TEST_BINARY)" exec ansible --version

# Runs all tests. The integration tests need `make test-setup` first.
.PHONY: test
test: build-test-binary
	TEST_BINARY="$(TEST_BINARY)" TEST_DUMMY="$(TEST_DUMMY)" go test -v ./...
