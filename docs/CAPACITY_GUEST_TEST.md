# Capacity validation: disposable guest procedure

Not run as part of offline validation. Use an isolated, disposable Linux guest
with ublk enabled and no valuable data; an operator must confirm all target
identities. Never use a development host or production device. Record the
candidate commit, kernel, configuration and test logs outside the checkout.

Run `nice -n 10 go test -p 2 -count=1 -run '^TestCapacityValidationBeforeControl$' .`
inside the guest. Then build `nice -n 10 make suite` and run
`nice -n 10 bin/ublk-suite -run '^features/resize$'` with the privileges required
by the guest. Record passes, failures and skips; a skip is not a pass. This
exercises existing kernel resize behavior, while the offline regression proves
invalid sizes fail before opening the controller. Inspect guest kernel logs and
verify cleanup. See `docs/VM_TESTING.md` for guest provisioning and cleanup.
This is not a power-loss or backend-durability test.
