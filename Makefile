# Makefile for go-ublk

# Include local overrides if present (gitignored)
-include Makefile.local

#==============================================================================
# Go Build Configuration
#==============================================================================

GOCMD    = go
GOBUILD  = $(GOCMD) build
GOCLEAN  = $(GOCMD) clean
GOTEST   = $(GOCMD) test
GOGET    = $(GOCMD) get
GOMOD    = $(GOCMD) mod

# Build flags
TAGS ?=

# Race detector: make RACE=1 <target>
RACE ?=
ifeq ($(RACE),1)
  BUILD_FLAGS = -race
  CGO_SETTING = CGO_ENABLED=1
else
  BUILD_FLAGS =
  CGO_SETTING = CGO_ENABLED=0
endif

# Binary targets
BINARIES = ublk-mem ublk-loop ublk-chown

#==============================================================================
# VM Configuration (override in Makefile.local or environment)
#==============================================================================

VM_HOST ?= $(UBLK_VM_HOST)
VM_USER ?= $(UBLK_VM_USER)
VM_DIR  ?= ~/ublk-test
VM_PASS ?= $(UBLK_VM_PASS)

# SSH command construction. Both are ?= so a Makefile.local can supply a whole
# transport instead of a host — e.g. a Lima VM needs `ssh -F ~/.lima/NAME/ssh.config`.
ifdef VM_PASS
  VM_SSH ?= sshpass -p "$(VM_PASS)" ssh -o StrictHostKeyChecking=no $(VM_USER)@$(VM_HOST)
  VM_SCP ?= sshpass -p "$(VM_PASS)" scp -o StrictHostKeyChecking=no
else
  VM_SSH ?= ssh $(VM_USER)@$(VM_HOST)
  VM_SCP ?= scp
endif

#==============================================================================
# Core Targets
#==============================================================================

.PHONY: all build verify suite release-check crash clean test test-unit test-uapi-fuzz test-integration test-large-io-kernel \
	test-large-io-kernel-compile deps tidy fmt lint vet help

all: deps build test

# Build all binaries
build: FORCE $(BINARIES)

ublk-mem: FORCE
	@mkdir -p bin
	@echo "Building ublk-mem$(if $(BUILD_FLAGS), (with race detector),)..."
	@$(CGO_SETTING) $(GOBUILD) $(BUILD_FLAGS) -o bin/ublk-mem ./examples/ublk-mem

# Standalone data-integrity oracle (test/verify) — drives the block device with
# a shadow-copy op stream; cross-compiles CGO-free for the target arch.
verify: FORCE
	@mkdir -p bin
	@echo "Building verify$(if $(BUILD_FLAGS), (with race detector),)..."
	@$(CGO_SETTING) $(GOBUILD) $(BUILD_FLAGS) -o bin/verify ./test/verify

# Real-kernel conformance suite (test/suite): a static binary that runs every
# device test as root and prints one JSON result per test. The matrix harness
# boots it under each kernel. Destructive: only run it on a disposable machine.
SUITE_BINARY ?= bin/ublk-suite
suite: FORCE
	@mkdir -p $(dir $(SUITE_BINARY))
	@echo "Building ublk-suite..."
	@CGO_ENABLED=0 GOOS=linux $(GOBUILD) -o $(SUITE_BINARY) ./test/suite

ublk-chown: FORCE
	@mkdir -p bin
	@echo "Building ublk-chown..."
	@$(CGO_SETTING) $(GOBUILD) $(BUILD_FLAGS) -o bin/ublk-chown ./examples/ublk-chown

ublk-loop: FORCE
	@mkdir -p bin
	@echo "Building ublk-loop$(if $(BUILD_FLAGS), (with race detector),)..."
	@$(CGO_SETTING) $(GOBUILD) $(BUILD_FLAGS) -o bin/ublk-loop ./examples/ublk-loop

# Crash / power-fail consistency oracle (test/crash) — self-describing blocks
# plus a durability witness, so it can verify data after its own process (or the
# whole machine) has died.
crash: FORCE
	@mkdir -p bin
	@echo "Building crash$(if $(BUILD_FLAGS), (with race detector),)..."
	@$(CGO_SETTING) $(GOBUILD) $(BUILD_FLAGS) -o bin/crash ./test/crash

# Control-plane checker (test/ctrl) — every control command against the running
# kernel, as root and as an unprivileged user. Creates devices: test guests only.
ctrltest: FORCE
	@mkdir -p bin
	@echo "Building ctrltest..."
	@$(CGO_SETTING) $(GOBUILD) $(BUILD_FLAGS) -o bin/ctrltest ./test/ctrl

clean:
	$(GOCLEAN)
	rm -rf bin/ build/

#==============================================================================
# Testing
#==============================================================================

test: test-unit

test-unit:
	@echo "Running unit tests..."
	$(GOTEST) -v ./...
	$(GOTEST) -v -tags=!integration ./test/unit/...

# Synthetic userspace fuzzing only. Each target has an explicit time budget;
# cap process/package concurrency as well as input sizes in the fuzz functions.
FUZZ_TIME ?= 30s
FUZZ_PARALLEL ?= 2
test-uapi-fuzz:
	GOMAXPROCS=$(FUZZ_PARALLEL) $(GOTEST) -p=$(FUZZ_PARALLEL) -parallel=$(FUZZ_PARALLEL) \
		-run='^$$' -fuzz='^FuzzFixedUAPI$$' -fuzztime=$(FUZZ_TIME) ./internal/uapi
	GOMAXPROCS=$(FUZZ_PARALLEL) $(GOTEST) -p=$(FUZZ_PARALLEL) -parallel=$(FUZZ_PARALLEL) \
		-run='^$$' -fuzz='^FuzzParamsUAPI$$' -fuzztime=$(FUZZ_TIME) ./internal/uapi
	GOMAXPROCS=$(FUZZ_PARALLEL) $(GOTEST) -p=$(FUZZ_PARALLEL) -parallel=$(FUZZ_PARALLEL) \
		-run='^$$' -fuzz='^FuzzUAPIEncodings$$' -fuzztime=$(FUZZ_TIME) ./internal/uapi
	GOMAXPROCS=$(FUZZ_PARALLEL) $(GOTEST) -p=$(FUZZ_PARALLEL) -parallel=$(FUZZ_PARALLEL) \
		-run='^$$' -fuzz='^FuzzCtrlDecoders$$' -fuzztime=$(FUZZ_TIME) ./internal/ctrl
	GOMAXPROCS=$(FUZZ_PARALLEL) $(GOTEST) -p=$(FUZZ_PARALLEL) -parallel=$(FUZZ_PARALLEL) \
		-run='^$$' -fuzz='^FuzzEngine$$' -fuzztime=$(FUZZ_TIME) ./internal/queue

# Everything CI checks, for a release candidate: formatting, vet, unit and race
# tests, and a longer fuzzing pass. The real-kernel gates (ublk-suite under the
# kernel matrix) run separately: see test/matrix and site/content/go-ublk/releases.md.
release-check:
	@test -z "$$(gofmt -l $$(git ls-files '*.go'))" || { gofmt -l $$(git ls-files '*.go'); exit 1; }
	$(GOCMD) vet ./...
	$(MAKE) test-unit
	$(MAKE) test-race
	$(MAKE) test-uapi-fuzz FUZZ_TIME=60s
	$(MAKE) suite

test-integration:
	@echo "Running integration tests (requires root and ublk kernel support)..."
	@if [ "$$(id -u)" != "0" ]; then \
		echo "Integration tests require root privileges"; \
		echo "Run: sudo make test-integration"; \
		exit 1; \
	fi
	$(GOTEST) -v -tags=integration ./test/integration/...

test-large-io-kernel:
	@if [ "$$GO_UBLK_DISPOSABLE_TEST" != "1" ]; then \
		echo "Set GO_UBLK_DISPOSABLE_TEST=1 only in a disposable ublk test guest"; \
		exit 2; \
	fi
	$(GOTEST) -count=1 -timeout=2m -v -tags=integration \
		-run '^TestDisposableLargeIOPublicRunnerPaths$$' ./test/integration

test-large-io-kernel-compile:
	@mkdir -p build
	$(GOTEST) -c -tags=integration -o build/large-io-kernel.test ./test/integration

test-race:
	@echo "Running tests with race detector..."
	$(GOTEST) -v -race ./...

benchmark:
	@echo "Running benchmarks..."
	$(GOTEST) -bench=. -benchmem ./...

# Fake-ring dispatch bookkeeping; no root or ublk device required on Linux.
DISPATCH_PACKAGE ?= ./internal/queue
BENCH_FLAGS ?= -count=3 -benchtime=1s
.PHONY: benchmark-dispatch
benchmark-dispatch:
	$(GOTEST) -run='^TestDispatchHotPathDoesNotAllocate$$' \
		-bench='^BenchmarkDispatch(Inline|Goroutine|Pool|Auto|Adaptive)$$' -benchmem $(BENCH_FLAGS) $(DISPATCH_PACKAGE)

# Local gates for dispatch candidates on hosts that cannot run Linux ublk.
DISPATCH_VM_DIR ?= .scratch/vm-bin
PORTABLE_PACKAGES = ./internal/completion ./internal/logging ./internal/uapi ./internal/validation
.PHONY: check-dispatch-linux test-dispatch-portable test-perf-cleanup dispatch-vm-binaries
check-dispatch-linux:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GOCMD) vet ./...
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GOBUILD) ./... ./examples/...

test-dispatch-portable:
	$(GOTEST) $(PORTABLE_PACKAGES)
	CGO_ENABLED=1 $(GOTEST) -race $(PORTABLE_PACKAGES)
	$(GOTEST) metrics.go metrics_test.go metrics_percentile_test.go
	CGO_ENABLED=1 $(GOTEST) -race metrics.go metrics_test.go metrics_percentile_test.go
	$(GOTEST) examples/ublk-loop/shutdown.go examples/ublk-loop/shutdown_test.go
	CGO_ENABLED=1 $(GOTEST) -race examples/ublk-loop/shutdown.go examples/ublk-loop/shutdown_test.go

test-perf-cleanup:
	bash -n scripts/perf-profile.sh
	python3 scripts/test-perf-cleanup.py

dispatch-vm-binaries: check-dispatch-linux
	@mkdir -p $(DISPATCH_VM_DIR)
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GOTEST) -c -o $(DISPATCH_VM_DIR)/queue.test ./internal/queue
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GOTEST) -c -o $(DISPATCH_VM_DIR)/ublk.test .
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GOTEST) -c -o $(DISPATCH_VM_DIR)/ublk-mem.test ./examples/ublk-mem
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GOTEST) -c -o $(DISPATCH_VM_DIR)/ublk-loop.test ./examples/ublk-loop
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GOBUILD) -o $(DISPATCH_VM_DIR)/ublk-mem ./examples/ublk-mem
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GOBUILD) -o $(DISPATCH_VM_DIR)/ublk-loop ./examples/ublk-loop
	cd $(DISPATCH_VM_DIR) && shasum -a 256 \
		queue.test ublk.test ublk-mem.test ublk-loop.test ublk-mem ublk-loop > SHA256SUMS

coverage:
	@echo "Generating coverage report..."
	$(GOTEST) -coverprofile=coverage.out ./...
	$(GOCMD) tool cover -html=coverage.out -o coverage.html
	@echo "Coverage report: coverage.html"

#==============================================================================
# Code Quality
#==============================================================================

deps:
	$(GOGET) -v ./...
	$(GOMOD) download

tidy:
	$(GOMOD) tidy

fmt:
	@echo "Running gofmt -s -w ..."
	@gofmt -s -w .
	@echo "Running goimports -w ..."
	@which goimports > /dev/null || go install golang.org/x/tools/cmd/goimports@latest
	@goimports -w .
	@echo "Code formatted"

lint:
	@echo "Checking formatting..."
	@UNFORMATTED=$$(gofmt -l . | grep -v '^vendor/' || true); \
	if [ -n "$$UNFORMATTED" ]; then \
		echo "Unformatted files:"; echo "$$UNFORMATTED"; \
		echo "Run 'make fmt' to fix"; exit 1; \
	fi
	@echo "Checking imports..."
	@which goimports > /dev/null || (echo "goimports not found"; exit 1)
	@BADIMPORTS=$$(goimports -l . | grep -v '^vendor/' || true); \
	if [ -n "$$BADIMPORTS" ]; then \
		echo "Bad imports:"; echo "$$BADIMPORTS"; \
		echo "Run 'make fmt' to fix"; exit 1; \
	fi
	@echo "Running golangci-lint..."
	@which golangci-lint > /dev/null || (echo "golangci-lint not found, skipping..."; exit 0)
	@golangci-lint run || exit 1
	@echo "Lint passed"

vet:
	$(GOCMD) vet ./...

check: fmt vet lint test

# CI target - runs exactly what GitHub Actions runs
ci:
	@echo "=== Running CI checks ==="
	@echo "1. Checking formatting..."
	@if [ -n "$$(gofmt -l .)" ]; then \
		echo "Code is not formatted. Run 'make fmt' to fix."; \
		gofmt -l .; \
		exit 1; \
	fi
	@echo "   ✓ Formatting OK"
	@echo "2. Running go vet..."
	@go vet ./...
	@echo "   ✓ Vet OK"
	@echo "3. Running unit tests..."
	@$(GOTEST) ./...
	@echo "   ✓ Tests OK"
	@echo "4. Running tests with race detector..."
	@$(GOTEST) -race ./...
	@echo "   ✓ Race tests OK"
	@echo "=== CI checks passed ==="

dev-setup: deps install-hooks
	@echo "Setting up development environment..."
	@which golangci-lint >/dev/null 2>&1 || go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest

# Install git hooks
install-hooks:
	@echo "Installing git hooks..."
	@cp scripts/pre-push .git/hooks/pre-push
	@chmod +x .git/hooks/pre-push
	@echo "Pre-push hook installed. CI checks will run before each push."

#==============================================================================
# Kernel Support Checks
#==============================================================================

check-kernel:
	@echo "Checking ublk kernel support..."
	@if [ -e /dev/ublk-control ]; then echo "✓ /dev/ublk-control exists"; \
	else echo "✗ /dev/ublk-control not found - run: sudo modprobe ublk_drv"; fi
	@if lsmod | grep -q ublk_drv; then echo "✓ ublk_drv module loaded"; \
	else echo "✗ ublk_drv not loaded - run: sudo modprobe ublk_drv"; fi

check-module:
	@if modinfo ublk_drv >/dev/null 2>&1; then modinfo ublk_drv | head -10; \
	else echo "ublk_drv module not available"; fi

#==============================================================================
# VM Testing (requires VM_HOST, VM_USER configured)
#==============================================================================

.PHONY: vm-check vm-copy vm-e2e vm-simple-e2e vm-benchmark vm-reset vm-stress vm-fuzz vm-verify vm-loop-e2e vm-crash vm-powerfail vm-shutdown-storm vm-soak storm-cycle vm-test-unit

# Check VM configuration before running VM targets
vm-check:
	@if [ -z "$(VM_HOST)" ] || [ -z "$(VM_USER)" ]; then \
		echo "Error: VM not configured"; \
		echo "Set VM_HOST and VM_USER in Makefile.local or environment:"; \
		echo "  export UBLK_VM_HOST=192.168.1.100"; \
		echo "  export UBLK_VM_USER=myuser"; \
		echo "  export UBLK_VM_PASS=mypassword  # or use SSH keys"; \
		echo ""; \
		echo "Or copy Makefile.local.example to Makefile.local and edit it."; \
		exit 1; \
	fi

vm-copy: vm-check ublk-mem
	@echo "Copying ublk-mem to VM..."
	@$(VM_SSH) "mkdir -p $(VM_DIR); sudo killall ublk-mem 2>/dev/null || true"
	@$(VM_SCP) bin/ublk-mem $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@echo "Copied."

vm-e2e: vm-copy
	@echo "Running e2e I/O test on VM..."
	@$(VM_SCP) scripts/vm-simple-e2e.sh $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@$(VM_SSH) "cd $(VM_DIR) && chmod +x ./vm-simple-e2e.sh && ./vm-simple-e2e.sh"
	@echo "VM e2e test completed"

vm-simple-e2e: vm-copy
	@echo "Running simple I/O test..."
	@$(VM_SCP) scripts/vm-simple-e2e.sh $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@timeout 60 $(VM_SSH) "cd $(VM_DIR) && chmod +x ./vm-simple-e2e.sh && ./vm-simple-e2e.sh" || \
		(echo "Test timed out" && $(MAKE) vm-trace && exit 1)

vm-benchmark: vm-copy
	@echo "Running benchmark on VM..."
	@$(VM_SCP) scripts/vm-quick-bench.sh $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@$(VM_SSH) "cd $(VM_DIR) && chmod +x ./vm-quick-bench.sh && ./vm-quick-bench.sh"
	@echo "VM benchmark completed"

# Fetch a file from the VM: make vm-fetch SRC=/tmp/cpu.prof DST=./cpu.prof
vm-fetch: vm-check
	@if [ -z "$(SRC)" ] || [ -z "$(DST)" ]; then \
		echo "Usage: make vm-fetch SRC=/path/on/vm DST=/path/local"; \
		exit 1; \
	fi
	$(VM_SCP) $(VM_USER)@$(VM_HOST):$(SRC) $(DST)

vm-reset: vm-check
	@echo "Hard reset VM..."
	@timeout 3 $(VM_SSH) 'sudo sh -c "echo 1 > /proc/sys/kernel/sysrq; echo b > /proc/sysrq-trigger"' || true
	@echo "Waiting for VM..."
	@for i in $$(seq 1 30); do \
		sleep 2; \
		if $(VM_SSH) 'echo ok' >/dev/null 2>&1; then echo "VM up"; break; fi; \
		echo "  ($$i/30)..."; \
	done
	@sleep 5
	@$(VM_SSH) 'sudo pkill -9 ublk-mem 2>/dev/null || true; sudo modprobe -r ublk_drv 2>/dev/null || true; sudo modprobe ublk_drv'
	@echo "VM reset complete"

vm-trace: vm-check
	@$(VM_SSH) 'sudo cat /sys/kernel/tracing/trace 2>/dev/null | tail -50 || echo "No trace available"'

vm-stress: ublk-mem
	@echo "Running 10x stress test..."
	@$(MAKE) vm-reset
	@for i in 1 2 3 4 5 6 7 8 9 10; do \
		echo "=== Iteration $$i/10 ==="; \
		timeout 60 $(MAKE) vm-e2e || exit 1; \
		timeout 180 $(MAKE) vm-benchmark || exit 1; \
	done
	@echo "All 10 iterations passed"

vm-fuzz: vm-copy
	@echo "Running comprehensive fuzz test on VM..."
	@$(VM_SCP) scripts/vm-fuzz.sh $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@$(VM_SSH) "cd $(VM_DIR) && chmod +x vm-fuzz.sh && sudo ./vm-fuzz.sh"
	@echo "VM fuzz test completed"

# Shadow-oracle data-integrity sweep across a queue/depth/direct matrix.
VERIFY_SIZE ?= 256M
VERIFY_DURATION ?= 15
vm-verify: ublk-mem verify
	@echo "Copying ublk-mem + verify + sweep driver to VM..."
	@$(VM_SSH) "mkdir -p $(VM_DIR); sudo killall ublk-mem 2>/dev/null || true"
	@$(VM_SCP) bin/ublk-mem $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@$(VM_SCP) bin/verify $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@$(VM_SCP) scripts/vm-verify.sh $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@echo "Running integrity sweep on VM..."
	@$(VM_SSH) "cd $(VM_DIR) && chmod +x vm-verify.sh && ./vm-verify.sh $(VERIFY_SIZE) $(VERIFY_DURATION)"

# Behavior the RAM backend cannot cover: file-offset mapping across teardown,
# discard that returns space, write-cache honesty, read-only, compression.
vm-loop-e2e: ublk-mem ublk-loop verify
	@echo "Copying examples + verify + loop e2e driver to VM..."
	@$(VM_SSH) "mkdir -p $(VM_DIR); sudo killall ublk-mem ublk-loop 2>/dev/null || true"
	@$(VM_SCP) bin/ublk-mem $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@$(VM_SCP) bin/ublk-loop $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@$(VM_SCP) bin/verify $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@$(VM_SCP) scripts/vm-loop-e2e.sh $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@echo "Running example e2e on VM..."
	@$(VM_SSH) "cd $(VM_DIR) && chmod +x vm-loop-e2e.sh && ./vm-loop-e2e.sh"

# Crash consistency: SIGKILL the daemon mid-write, recover, verify no lost /
# torn / aliased data (TODO Phase 2).
CRASH_CYCLES ?= 6
CRASH_SIZE ?= 256M
vm-crash: ublk-loop crash
	@echo "Copying ublk-loop + crash oracle + driver to VM..."
	@$(VM_SSH) "mkdir -p $(VM_DIR); sudo pkill -9 -x ublk-loop 2>/dev/null || true"
	@$(VM_SCP) bin/ublk-loop $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@$(VM_SCP) bin/crash $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@$(VM_SCP) scripts/vm-crash.sh $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@echo "Running crash-consistency cycles on VM..."
	@$(VM_SSH) "cd $(VM_DIR) && chmod +x vm-crash.sh && ./vm-crash.sh kill $(CRASH_CYCLES) $(CRASH_SIZE)"

# Real power-fail: arm the writer, hard-reset the machine out from under it with
# sysrq, then verify on the surviving image. Only this loses the page cache, so
# only this tests whether a flush actually reached the disk.
vm-powerfail: ublk-loop crash
	@echo "Copying ublk-loop + crash oracle + driver to VM..."
	@$(VM_SSH) "mkdir -p $(VM_DIR); sudo pkill -9 -x ublk-loop 2>/dev/null || true"
	@$(VM_SCP) bin/ublk-loop $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@$(VM_SCP) bin/crash $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@$(VM_SCP) scripts/vm-crash.sh $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@$(VM_SSH) "cd $(VM_DIR) && chmod +x vm-crash.sh && ./vm-crash.sh arm $(CRASH_SIZE)"
	@echo "Hard-resetting VM via sysrq (no cache flush)..."
	@timeout 3 $(VM_SSH) 'sudo sh -c "echo 1 > /proc/sys/kernel/sysrq; echo b > /proc/sysrq-trigger"' || true
	@echo "Waiting for VM to come back..."
	@for i in $$(seq 1 60); do \
		sleep 5; \
		if $(VM_SSH) 'echo ok' >/dev/null 2>&1; then echo "VM up"; break; fi; \
	done
	@$(VM_SSH) "cd $(VM_DIR) && ./vm-crash.sh verify $(CRASH_SIZE)"

# Systemd shutdown storm: reboot the machine NORMALLY while a mounted ublk
# device is under load, so systemd runs its full stop-everything/unmount
# sequence against a daemon it is concurrently killing. Unlike vm-powerfail
# (sysrq, no shutdown at all) this exercises the ordering, and it is the path
# the one real x86 teardown oops came from.
#
# The scan of the host's serial log is the channel that survives a guest too
# dead to write its own journal; VM_SERIAL_LOG points at it (Lima writes the
# hvc0 console there). Override in Makefile.local for a different VM transport.
# An empty value degrades the test to journal-only, so it says so loudly.
STORM_CYCLES ?= 3
STORM_SIZE   ?= 1G
# STORM_ARM=arm       daemon as a bare background process in the ssh session scope
# STORM_ARM=arm-unit  daemon as a systemd service, with the mount ordered
#                     After=/Requires= it so the filesystem unmounts first. This is
#                     the control that says whether a wedge is go-ublk's problem or
#                     the deployment's; see vm-shutdown-storm.sh.
STORM_ARM    ?= arm
VM_SERIAL_LOG ?= $(HOME)/.lima/ublk/serialv.log
STORM_OOPS_RE = Oops|BUG:|Call trace:|Unable to handle|Internal error|general protection|kernel NULL pointer|KASAN|refcount_t|soft lockup

# Soak: hours of verified fs I/O through the shipped systemd units, with crash
# and upgrade handoffs in the first half and a leak check in the second.
SOAK_HOURS ?= 4
SOAK_SIZE ?= 2G
SOAK_EVENT_S ?= 300
vm-soak: ublk-loop
	@$(VM_SSH) "mkdir -p $(VM_DIR)/systemd"
	@$(VM_SCP) bin/ublk-loop scripts/vm-soak.sh $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@$(VM_SCP) examples/systemd/ublk-loop@.service examples/systemd/srv-ublk0.mount $(VM_USER)@$(VM_HOST):$(VM_DIR)/systemd/
	@$(VM_SSH) "cd $(VM_DIR) && chmod +x vm-soak.sh && ./vm-soak.sh $(SOAK_HOURS) $(SOAK_SIZE) $(SOAK_EVENT_S)"

vm-shutdown-storm: ublk-loop
	@echo "=============================================="
	@echo "  systemd shutdown storm: $(STORM_CYCLES) cycle(s) + 1 selftest"
	@echo "=============================================="
	@$(VM_SSH) "mkdir -p $(VM_DIR); sudo umount /mnt/ublk-storm 2>/dev/null; sudo pkill -9 -x ublk-loop 2>/dev/null; sleep 1; true"
	@$(VM_SCP) bin/ublk-loop $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@$(VM_SCP) scripts/vm-shutdown-storm.sh $(VM_USER)@$(VM_HOST):$(VM_DIR)/
	@$(VM_SSH) "cd $(VM_DIR) && chmod +x vm-shutdown-storm.sh"
	@echo ""
	@echo "----- SELFTEST: prove the detector can fail -----"
	@$(VM_SSH) "cd $(VM_DIR) && ./vm-shutdown-storm.sh selftest-install"
	@$(MAKE) --no-print-directory storm-cycle STORM_CHECK=check-expect-detect
	@$(VM_SSH) "cd $(VM_DIR) && ./vm-shutdown-storm.sh selftest-remove"
	@echo ""
	@i=1; while [ $$i -le $(STORM_CYCLES) ]; do \
		echo "----- STORM CYCLE $$i/$(STORM_CYCLES) -----"; \
		$(MAKE) --no-print-directory storm-cycle STORM_CHECK=check || exit 1; \
		i=$$((i + 1)); \
	done
	@echo "=============================================="
	@echo "  SHUTDOWN STORM: all cycles passed"
	@echo "=============================================="

# One arm -> reboot -> check cycle. STORM_CHECK selects whether a detected
# kernel trace is the expected result (selftest) or a failure (real run).
storm-cycle:
	@if [ -f "$(VM_SERIAL_LOG)" ]; then \
		wc -c < "$(VM_SERIAL_LOG)" | tr -d ' ' > /tmp/ublk-storm-serial-mark; \
	else \
		echo "WARNING: VM_SERIAL_LOG=$(VM_SERIAL_LOG) not found — host-side console"; \
		echo "         scan is DISABLED for this run (journal-only detection)."; \
		echo 0 > /tmp/ublk-storm-serial-mark; \
	fi
	@$(VM_SSH) "cd $(VM_DIR) && ./vm-shutdown-storm.sh $(STORM_ARM) $(STORM_SIZE)"
	@echo "Rebooting VM normally (systemd shutdown sequence) while under load..."
	@timeout 15 $(VM_SSH) 'sudo systemctl reboot' >/dev/null 2>&1 || true
	@echo "Waiting for VM to come back..."
	@up=0; for i in $$(seq 1 60); do \
		sleep 5; \
		if $(VM_SSH) 'echo ok' >/dev/null 2>&1; then echo "VM up after $$((i * 5))s"; up=1; break; fi; \
	done; \
	if [ $$up = 0 ]; then \
		echo "FAIL: VM never came back after 300s — the shutdown itself wedged."; \
		echo "--- host serial log tail ---"; \
		tail -c 4000 "$(VM_SERIAL_LOG)" 2>/dev/null; \
		exit 1; \
	fi
	@echo "--- host serial-log scan (survives a guest that cannot log) ---"
	@mark=$$(cat /tmp/ublk-storm-serial-mark); \
	if [ "$$mark" != "0" ] && [ -f "$(VM_SERIAL_LOG)" ]; then \
		hits=$$(tail -c +$$mark "$(VM_SERIAL_LOG)" 2>/dev/null | grep -aE '$(STORM_OOPS_RE)' | head -40); \
		if [ -n "$$hits" ]; then \
			echo "  DETECTED on the serial console:"; \
			echo "$$hits" | sed 's/^/    /'; \
			if [ "$(STORM_CHECK)" = "check-expect-detect" ]; then \
				echo "  PASS (selftest): host console carried the injected backtrace"; \
			else \
				echo "  FAIL: kernel taint on the console across the shutdown storm"; \
				exit 1; \
			fi; \
		else \
			if [ "$(STORM_CHECK)" = "check-expect-detect" ]; then \
				echo "  NOTE: nothing on the host console; relying on the in-guest journal check."; \
			else \
				echo "  PASS: host console clean"; \
			fi; \
		fi; \
	fi
	@$(VM_SSH) "cd $(VM_DIR) && ./vm-shutdown-storm.sh $(STORM_CHECK)"

# The unit tests are Linux-only (io_uring syscalls), so `make test-unit` cannot
# run on a macOS dev box at all. This cross-compiles the test binaries and runs
# them on the VM, which is the only way to actually satisfy the pre-commit gate
# from here.
TEST_PKGS = . ./internal/ctrl ./internal/logging ./internal/queue ./internal/uapi ./internal/uring ./examples/ublk-mem ./examples/ublk-loop ./test/unit
vm-test-unit: vm-check
	@# Both staging dirs are cleared first: a leftover .test from an older run,
	@# here or on the VM, would be executed alongside the fresh ones and counted
	@# as a pass for a package that no longer builds that way.
	@mkdir -p bin/tests
	@rm -f bin/tests/*.test
	@for pkg in $(TEST_PKGS); do \
		name=$$(echo $$pkg | sed 's|^\.$$|root|; s|^\./||; s|/|_|g'); \
		echo "Building $$name.test..."; \
		CGO_ENABLED=0 GOOS=linux $(GOTEST) -c -o bin/tests/$$name.test $$pkg || exit 1; \
	done
	@$(VM_SSH) "mkdir -p $(VM_DIR)/tests && rm -f $(VM_DIR)/tests/*.test"
	@$(VM_SCP) bin/tests/*.test $(VM_USER)@$(VM_HOST):$(VM_DIR)/tests/
	@echo "Running unit tests on VM..."
	@$(VM_SSH) "cd $(VM_DIR)/tests && fail=0; for t in *.test; do \
		echo \"--- \$$t ---\"; sudo ./\$$t -test.timeout=5m || fail=1; \
	done; exit \$$fail"

# Alias for backwards compatibility
test-vm: vm-simple-e2e

#==============================================================================
# Race Detector Variants
#==============================================================================

vm-e2e-racedetect:
	@$(MAKE) RACE=1 vm-e2e

vm-simple-e2e-racedetect:
	@$(MAKE) RACE=1 vm-simple-e2e

#==============================================================================
# VM Kernel Management
#==============================================================================

.PHONY: vm-kernel vm-kernel-list vm-kernel-install vm-kernel-switch

# Show current kernel
vm-kernel: vm-check
	@$(VM_SSH) "uname -r"

# List available and installed kernels
vm-kernel-list: vm-check
	@echo "=== Installed kernels ==="
	@$(VM_SSH) "dpkg -l | grep linux-image | grep -E '^ii' | awk '{print \$$2, \$$3}'"
	@echo ""
	@echo "=== Available 6.8 kernels ==="
	@$(VM_SSH) "apt-cache search linux-image-6.8 | grep generic | grep -v unsigned | sort -V | tail -5"

# Install a specific kernel: make vm-kernel-install VER=6.8.0-31
vm-kernel-install: vm-check
	@if [ -z "$(VER)" ]; then \
		echo "Usage: make vm-kernel-install VER=6.8.0-31"; \
		exit 1; \
	fi
	@echo "Installing kernel $(VER)..."
	@$(VM_SSH) "sudo apt-get update && sudo apt-get install -y linux-image-$(VER)-generic linux-modules-$(VER)-generic"

# Switch to a kernel and reboot: make vm-kernel-switch VER=6.8.0-31
vm-kernel-switch: vm-check
	@if [ -z "$(VER)" ]; then \
		echo "Usage: make vm-kernel-switch VER=6.8.0-31"; \
		exit 1; \
	fi
	@echo "Setting default kernel to $(VER) and rebooting..."
	@$(VM_SSH) "sudo grub-set-default 'Advanced options for Ubuntu>Ubuntu, with Linux $(VER)-generic' && sudo update-grub"
	@$(VM_SSH) "sudo reboot" || true
	@echo "Waiting for VM to reboot..."
	@sleep 10
	@for i in $$(seq 1 30); do \
		if $(VM_SSH) 'uname -r' 2>/dev/null; then break; fi; \
		sleep 2; \
		echo "  ($$i/30)..."; \
	done

# Quick downgrade to 6.8 (oldest available on 24.04)
vm-kernel-6.8: vm-check
	@echo "Installing and switching to kernel 6.8.0-31..."
	@$(VM_SSH) "sudo apt-get update && sudo DEBIAN_FRONTEND=noninteractive apt-get install -y linux-image-6.8.0-31-generic linux-modules-6.8.0-31-generic linux-modules-extra-6.8.0-31-generic" || true
	@$(VM_SSH) "sudo grub-set-default 'Advanced options for Ubuntu>Ubuntu, with Linux 6.8.0-31-generic' && sudo update-grub"
	@$(VM_SSH) "sudo reboot" || true
	@echo "Waiting for VM to reboot..."
	@sleep 10
	@for i in $$(seq 1 30); do \
		if $(VM_SSH) 'uname -r' 2>/dev/null; then break; fi; \
		sleep 2; \
		echo "  ($$i/30)..."; \
	done
	@$(VM_SSH) "sudo modprobe ublk_drv"
	@echo "Done. Kernel: $$($(VM_SSH) 'uname -r')"

# Switch back to latest kernel (6.11)
vm-kernel-latest: vm-check
	@echo "Switching to latest kernel..."
	@$(VM_SSH) "sudo grub-set-default 0 && sudo update-grub"
	@$(VM_SSH) "sudo reboot" || true
	@echo "Waiting for VM to reboot..."
	@sleep 10
	@for i in $$(seq 1 30); do \
		if $(VM_SSH) 'uname -r' 2>/dev/null; then break; fi; \
		sleep 2; \
		echo "  ($$i/30)..."; \
	done
	@$(VM_SSH) "sudo modprobe ublk_drv"
	@echo "Done. Kernel: $$($(VM_SSH) 'uname -r')"

#==============================================================================
# Kernel Matrix (test/matrix): boot the payload under many kernels in QEMU
#==============================================================================

.PHONY: matrix-toolbox matrix-userland matrix-payload matrix-fetch matrix-extract matrix-run \
	matrix-report matrix-native

# Downloads, extracted kernels, builds and run logs; never the repo.
MATRIX_HOME ?= $(HOME)/goublk-matrix
# Prefix for the steps that need qemu/cpio/rpm2cpio/depmod. Empty runs them on
# the host (CI). On a host without them, run them in the toolbox image:
#   MATRIX_RUNNER = docker run --rm -v $(MATRIX_HOME):$(MATRIX_HOME) -v $(CURDIR):$(CURDIR) \
#                   -w $(CURDIR) -e MATRIX_HOME=$(MATRIX_HOME) goublk-matrix
MATRIX_RUNNER ?=
# Kernel ids or globs (see `python3 test/matrix/fetch.py list`); empty = all.
KERNELS ?=
# Distro rows to fetch (globs over distros.tsv ids); MAINLINE_LATEST=N limits
# mainline to the newest N series (0 = every series from v6.0).
DISTROS ?= *
MAINLINE_LATEST ?= 0
ACCEL ?= tcg
JOBS ?= 4
MATRIX_RUNS ?= $(lastword $(sort $(wildcard $(MATRIX_HOME)/runs/*)))
MATRIX_ENV = env MATRIX_HOME=$(MATRIX_HOME) ACCEL=$(ACCEL) JOBS=$(JOBS) \
	$(if $(MEM),MEM=$(MEM)) $(if $(SMP),SMP=$(SMP)) $(if $(TIMEOUT),TIMEOUT=$(TIMEOUT)) \
	$(if $(SCALE),SCALE=$(SCALE)) $(if $(PROFILE),PROFILE=$(PROFILE)) $(if $(TESTS),TESTS="$(TESTS)") \
	$(if $(QEMU),QEMU="$(QEMU)") $(if $(RUN_ID),RUN_ID=$(RUN_ID)) \
	$(if $(SUITE_RUN),SUITE_RUN='$(SUITE_RUN)') $(if $(SUITE_SKIP),SUITE_SKIP='$(SUITE_SKIP)')

matrix-toolbox:
	docker build -t goublk-matrix test/matrix

matrix-userland:
	@MATRIX_HOME=$(MATRIX_HOME) bash test/matrix/build-userland.sh

matrix-payload:
	@MATRIX_HOME=$(MATRIX_HOME) bash test/matrix/build-payload.sh

matrix-fetch:
	MATRIX_HOME=$(MATRIX_HOME) python3 test/matrix/fetch.py mainline --latest $(MAINLINE_LATEST)
	MATRIX_HOME=$(MATRIX_HOME) python3 test/matrix/fetch.py distro "$(DISTROS)"

matrix-extract:
	$(MATRIX_RUNNER) $(MATRIX_ENV) bash test/matrix/extract.sh "$(KERNELS)"

matrix-run: matrix-payload
	@test -f $(MATRIX_HOME)/build/userland.cpio || $(MAKE) --no-print-directory matrix-userland
	$(MATRIX_RUNNER) $(MATRIX_ENV) bash test/matrix/run-matrix.sh "$(KERNELS)"

# Fold the latest run (or MATRIX_RUNS="dir1 dir2", later wins) into the
# committed results: test/matrix/results/{matrix.json,summary.md,...}.
matrix-report:
	MATRIX_HOME=$(MATRIX_HOME) python3 test/matrix/fetch.py manifest
	python3 test/matrix/report.py aggregate $(MATRIX_RUNS) --out test/matrix/results \
		--manifest $(MATRIX_HOME)/cache/kernels.json

# The payload against the host's own kernel, no VM (CI runner job; needs root).
matrix-native: matrix-payload
	sudo $(MATRIX_ENV) bash test/matrix/run-native.sh

#==============================================================================
# Docs site (Hugo; source in site/, output in site/public, gitignored)
#==============================================================================

HUGO ?= hugo
SITE_DIR = site

.PHONY: site site-serve site-check

# Build the static site. Any Hugo warning fails the build, and so does an
# internal Markdown link to a page that does not exist.
site:
	@echo "Building docs site..."
	@$(HUGO) --source $(SITE_DIR) --gc --minify --cleanDestinationDir --panicOnWarning

# Local preview with live reload on http://localhost:1313/
site-serve:
	@$(HUGO) server --source $(SITE_DIR) --bind 127.0.0.1 --port 1313

# Build, then check every internal link and #fragment in the generated HTML.
site-check: site
	@python3 $(SITE_DIR)/check-links.py $(SITE_DIR)/public

#==============================================================================
# Help
#==============================================================================

help:
	@echo "go-ublk Makefile"
	@echo ""
	@echo "Build:"
	@echo "  make build          Build all binaries"
	@echo "  make clean          Clean build artifacts"
	@echo "  make RACE=1 build   Build with race detector"
	@echo ""
	@echo "Test:"
	@echo "  make test           Run unit tests"
	@echo "  make test-race      Run tests with race detector"
	@echo "  make benchmark      Run benchmarks"
	@echo "  make coverage       Generate coverage report"
	@echo ""
	@echo "Code Quality:"
	@echo "  make fmt            Format code"
	@echo "  make vet            Run go vet"
	@echo "  make ci             Run all CI checks (same as GitHub Actions)"
	@echo "  make install-hooks  Install pre-push hook to run CI before push"
	@echo ""
	@echo "VM Testing (requires configuration, see Makefile.local.example):"
	@echo "  make vm-simple-e2e  Simple I/O test"
	@echo "  make vm-e2e         Full e2e test"
	@echo "  make vm-benchmark   Performance benchmark"
	@echo "  make vm-fuzz        Comprehensive fuzz test (30s/test)"
	@echo "  make vm-stress      10x stress test"
	@echo "  make vm-reset       Hard reset VM"
	@echo ""
	@echo "Docs site:"
	@echo "  make site           Build the Hugo site into site/public"
	@echo "  make site-serve     Preview the site on http://localhost:1313/"
	@echo "  make site-check     Build, then check internal links and anchors"
	@echo "  (deploy: bash site/deploy.sh, see the script header)"
	@echo ""
	@echo "Kernel:"
	@echo "  make check-kernel   Check ublk kernel support"
	@echo ""
	@echo "Kernel matrix (see test/matrix/README.md):"
	@echo "  make matrix-fetch [DISTROS=glob] [MAINLINE_LATEST=N]  Fetch kernels"
	@echo "  make matrix-extract   Unpack fetched kernels"
	@echo "  make matrix-run [KERNELS=glob] [ACCEL=tcg|kvm] [JOBS=N]  Boot them with the payload"
	@echo "  make matrix-report    Write test/matrix/results from the latest run"
	@echo ""
	@echo "VM Kernel Management:"
	@echo "  make vm-kernel      Show current VM kernel"
	@echo "  make vm-kernel-list List installed/available kernels"
	@echo "  make vm-kernel-6.8  Downgrade to kernel 6.8 (minimum supported)"
	@echo "  make vm-kernel-switch VER=6.8.0-31  Switch to specific kernel"

FORCE:

# Deterministic no-device pending lifecycle gates. The explicit file-list runs
# production transition/resource code with a portable platform adapter.
LIFECYCLE_PORTABLE_FILES = lifecycle.go lifecycle_resources.go errors.go lifecycle_portable_test.go pending_lifecycle_test.go lifecycle_sequence_test.go lifecycle_race_test.go lifecycle_bench_test.go pending_stop_test.go constructor_ownership_test.go lifecycle_chain_oracle_test.go
.PHONY: test-lifecycle-portable test-pending-control-model test-lifecycle-linux lifecycle-acceptance-binaries
test-lifecycle-portable:
	$(GOTEST) -count=1 -parallel=2 -timeout=30s $(LIFECYCLE_PORTABLE_FILES)
	CGO_ENABLED=1 $(GOTEST) -race -count=1 -parallel=2 -timeout=30s $(LIFECYCLE_PORTABLE_FILES)

test-pending-control-model: test-lifecycle-portable
	$(GOTEST) -count=1 -parallel=2 -timeout=30s ./internal/completion
	$(GOTEST) -count=1 -parallel=2 -timeout=30s -run='^Test(PendingControl|ContextAbandons|CancellingRing|AbandonedCommand|LateAddDev)' ./internal/ctrl
	CGO_ENABLED=1 $(GOTEST) -race -count=1 -parallel=2 -timeout=30s ./internal/completion
	CGO_ENABLED=1 $(GOTEST) -race -count=1 -parallel=2 -timeout=30s -run='^Test(PendingControl|ContextAbandons|CancellingRing|AbandonedCommand|LateAddDev)' ./internal/ctrl

# Independent retained-review probes: synthetic transport branches only.
# The build tag includes acquisition adapters without adding them to normal builds.
.PHONY: test-review-control-model test-review-public-race
test-review-control-model:
	$(GOTEST) -json -count=1 -parallel=2 -timeout=30s -run='^TestReviewMinimizedHistories$$' lifecycle.go lifecycle_resources.go lifecycle_review_model_test.go
	$(GOTEST) -json -tags=ublk_review -count=1 -parallel=2 -timeout=30s -run='^TestReviewRealTransportSQFull$$' .

test-review-public-race:
	CGO_ENABLED=1 $(GOTEST) -race -json -tags=ublk_review -count=1 -parallel=2 -timeout=30s -run='^TestReview' .

# Fixture-only Linux adapter execution; separate from real-kernel acceptance.
test-lifecycle-linux:
	$(GOTEST) -count=1 -parallel=2 -timeout=2m -run='^(TestLifecycle|TestFailedConstructor|TestDevice(PendingStop|ReapedStop|UnreapedStop|LifecycleAPIPreconditions))' .
	CGO_ENABLED=1 $(GOTEST) -race -count=1 -parallel=2 -timeout=2m -run='^(TestLifecycle|TestFailedConstructor|TestDevice(PendingStop|ReapedStop|UnreapedStop|LifecycleAPIPreconditions))' .

# Compile artifacts only; no test, CLI, daemon or suite binary is executed.
lifecycle-acceptance-binaries: dispatch-vm-binaries
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GOTEST) -c -o $(DISPATCH_VM_DIR)/ctrl.test ./internal/ctrl
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GOTEST) -c -o $(DISPATCH_VM_DIR)/completion.test ./internal/completion
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GOTEST) -c -o $(DISPATCH_VM_DIR)/uring.test ./internal/uring
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GOTEST) -c -tags=integration -o $(DISPATCH_VM_DIR)/integration.test ./test/integration
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GOBUILD) -o $(DISPATCH_VM_DIR)/ublk-suite ./test/suite
	cd $(DISPATCH_VM_DIR) && sha256sum \
		queue.test ublk.test ctrl.test completion.test uring.test integration.test \
		ublk-mem.test ublk-loop.test ublk-mem ublk-loop ublk-suite > SHA256SUMS

.PHONY: test-v03-consumers
test-v03-consumers:
	python3 scripts/check-v03-consumers.py

# The explicitly excluded native-ring inventory is REQUIRED-UNRUN on hosts
# denying io_uring_setup. A successful result qualifies only no-device logic.
# Native io_uring and full unit/race qualification remain separate guest gates.
V03_NATIVE_RING_RE = ^($(shell paste -sd '|' scripts/v03-native-ring-tests.txt))$$
.PHONY: test-v03-no-device test-v03-no-device-race
test-v03-no-device:
	$(GOTEST) -json -count=1 -parallel=2 -timeout=2m -skip='$(V03_NATIVE_RING_RE)' ./...

test-v03-no-device-race:
	CGO_ENABLED=1 $(GOTEST) -race -json -count=1 -parallel=2 -timeout=2m -skip='$(V03_NATIVE_RING_RE)' ./...

# Bounded synthetic safety fuzzing; no kernel/devices/providers or live data.
.PHONY: test-v03-safety-fuzz
test-v03-safety-fuzz:
	$(GOTEST) -p=2 -parallel=2 -run='^$$' -fuzz='^FuzzRingLayout$$' -fuzztime=$(FUZZ_TIME) ./internal/validation
	$(GOTEST) -p=2 -parallel=2 -run='^$$' -fuzz='^FuzzRequestRange$$' -fuzztime=$(FUZZ_TIME) ./internal/validation
	$(GOTEST) -p=2 -parallel=2 -run='^$$' -fuzz='^FuzzCompletionSchedule$$' -fuzztime=$(FUZZ_TIME) ./internal/completion

.PHONY: check-v03-local
V03_LOCAL_OUT ?= .scratch/local-candidate
V03_REUSE_FUZZ_FROM ?=
check-v03-local:
	python3 scripts/check-v03-local.py --output $(V03_LOCAL_OUT) $(if $(V03_REUSE_FUZZ_FROM),--reuse-fuzz-from $(V03_REUSE_FUZZ_FROM))


.PHONY: test-lifecycle-oracle
test-lifecycle-oracle:
	$(GOTEST) -json -count=1 -parallel=2 -timeout=30s -run='^TestLifecycleChainOracle$$' .
	CGO_ENABLED=1 $(GOTEST) -race -json -count=1 -parallel=2 -timeout=30s -run='^TestLifecycleChainOracle$$' $(LIFECYCLE_PORTABLE_FILES)

.PHONY: test-v03-migration
V03_MIGRATION_OUT ?= .scratch/migration
test-v03-migration:
	python3 scripts/check-v03-migration.py --output $(V03_MIGRATION_OUT)
