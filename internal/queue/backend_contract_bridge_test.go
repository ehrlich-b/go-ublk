package queue

// dispatchContract uses the engine's normal panic recovery and completion path.
func DispatchContract(h Handler, op Op, data []byte) (int32, bool) {
	e := newEngine(engineConfig{handler: h})
	r := &Request{e: e, Op: op, Length: int64(len(data)), Data: data}
	r.state.Store(reqDispatching)
	e.call(r)
	return r.result, r.state.Load() == reqDone
}
