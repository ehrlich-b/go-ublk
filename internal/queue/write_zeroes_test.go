package queue

// RequestForAdapterTest supplies the completion state used by the engine.
func RequestForAdapterTest(op Op, length int64, data []byte) *Request {
	r := &Request{e: newEngine(engineConfig{}), Op: op, Length: length, Data: data}
	r.state.Store(reqDispatching)
	return r
}
