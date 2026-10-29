# Abandoned ADD ownership

`AddDev` can return an `InFlightError` when its context ends after ADD has
been submitted. `Done` and `Result` describe the ADD itself. Its `Cleanup()`
receipt separately reports whether no device was created, deletion completed,
deletion failed, or the outcome is still pending. `Wait` and `Retry` take a
caller-bounded context. Retrying is serialized and cannot submit a second
DEL while an earlier DEL is unresolved. A known failure retains its cause and
can be retried; an unknown transport outcome remains pending because retrying
might race a mutation still executing in the kernel. The ring marks published
but unreaped commands with `ErrCtrlTimeout`; a failure before submission is
known and does not hold a SET dependency or prevent a DEL retry. `PendingAddCleanups`
allows the controller's retained owners to be inspected after `Close`.

Close rejects new public commands but retains the transport required by these
owners. Cleanup excludes new SET_PARAMS operations for the device and waits
for previously submitted SET_PARAMS operations to be reaped before deletion.
An unobservable ADD, SET, or DEL outcome may retain resources indefinitely;
a timeout does not establish that the kernel stopped. If ADD succeeded but
cleared requested features, `AddCleanupError` also exposes the cleanup receipt
when rollback fails or remains pending, while preserving the original cause.
The public `CreateContext` path exposes these receipts as `CreationError` and
uses `CleanupDevice` for a known device when SET or negotiation fails. The
receipt survives the creation controller closing and supports retry after a
known DEL failure.
