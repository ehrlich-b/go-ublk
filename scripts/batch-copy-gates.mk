# Invoke from the checkout root after sourcing scripts/batch-copy-env.sh in Bash.
include Makefile

.PHONY: batch-copy-selectors batch-copy-artifacts
batch-copy-selectors:
	$(GOTEST) examples/ublk-mem/measurement.go examples/ublk-mem/measurement_test.go
	$(GOTEST) examples/ublk-loop/measurement.go examples/ublk-loop/measurement_test.go

# Never binds pre-existing binaries without rebuilding against this snapshot.
batch-copy-artifacts:
	@mkdir -p $(DISPATCH_VM_DIR)
	python3 -B scripts/batch-copy-build.py --snapshot $(DISPATCH_VM_DIR)/batch-copy-source.json --binary-dir $(DISPATCH_VM_DIR)
	$(MAKE) -j1 dispatch-vm-binaries DISPATCH_VM_DIR=$(DISPATCH_VM_DIR)
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GOBUILD) -o $(DISPATCH_VM_DIR)/verify ./test/verify
	$(GOCMD) version > $(DISPATCH_VM_DIR)/batch-copy-toolchain.txt
	python3 -B scripts/batch-copy-build.py --seal $(DISPATCH_VM_DIR)/batch-copy-source.json --binary-dir $(DISPATCH_VM_DIR)
