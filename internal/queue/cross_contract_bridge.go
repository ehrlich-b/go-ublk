//go:build integrationtest

package queue

// IntegrationTestDispatch drives the recovered handler with the same request
// completion state used by the queue engine, without opening a device.
func IntegrationTestDispatch(h Handler, data, metadata []byte) (int32, bool) {
	r := &Request{e: newEngine(engineConfig{}), Op: OpWrite, Flags: FlagFUA, Length: int64(len(data)), Data: data, Integrity: metadata}
	r.state.Store(reqDispatching)
	h.HandleRequest(r)
	return r.result, r.state.Load() == reqDone
}
