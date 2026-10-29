package ublk_test

import ublk "github.com/ehrlich-b/go-ublk"

type integrityFUAConsumer struct{ *ublk.MockBackend }

func (integrityFUAConsumer) ReadIntegrity([]byte, int64) error  { return nil }
func (integrityFUAConsumer) WriteIntegrity([]byte, int64) error { return nil }
func (integrityFUAConsumer) WriteAtFUAWithIntegrity(data, metadata []byte, off int64) (int, error) {
	return len(data), nil
}

var _ ublk.IntegrityFUABackend = integrityFUAConsumer{}
