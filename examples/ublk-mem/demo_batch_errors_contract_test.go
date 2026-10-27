package main

import (
	"errors"
	"github.com/ehrlich-b/go-ublk"
	"io"
	"reflect"
	"strings"
	"testing"
)

type TestDemoBatchErrorsContractBackend struct {
	calls []string
	n     int
	err   error
}

func (b *TestDemoBatchErrorsContractBackend) ReadAt(p []byte, o int64) (int, error) {
	return len(p), nil
}
func (b *TestDemoBatchErrorsContractBackend) WriteAt(p []byte, o int64) (int, error) {
	b.calls = append(b.calls, "write")
	return b.n, b.err
}
func (b *TestDemoBatchErrorsContractBackend) Size() int64  { return 4096 }
func (b *TestDemoBatchErrorsContractBackend) Close() error { return nil }
func (b *TestDemoBatchErrorsContractBackend) Flush() error { return nil }

type TestDemoBatchErrorsContractDiscard struct {
	*TestDemoBatchErrorsContractBackend
	derr error
}

func (b *TestDemoBatchErrorsContractDiscard) Discard(o, n int64) error {
	b.calls = append(b.calls, "discard")
	return b.derr
}
func TestDemoBatchErrorsContract(t *testing.T) {
	sentinel := errors.New("backend sentinel")
	for _, tc := range []struct {
		name  string
		b     ublk.Backend
		ops   []demoOperation
		want  error
		trace []string
	}{
		{"unsupported", &TestDemoBatchErrorsContractBackend{}, []demoOperation{{length: 1}, {data: []byte{1}}}, errors.ErrUnsupported, nil},
		{"short", &TestDemoBatchErrorsContractBackend{n: 0}, []demoOperation{{data: []byte{1}}, {data: []byte{2}}}, io.ErrShortWrite, []string{"write"}},
		{"negative", &TestDemoBatchErrorsContractBackend{n: -1}, []demoOperation{{data: []byte{1}}}, io.ErrShortWrite, []string{"write"}},
		{"oversized", &TestDemoBatchErrorsContractBackend{n: 2}, []demoOperation{{data: []byte{1}}}, io.ErrShortWrite, []string{"write"}},
		{"write-error", &TestDemoBatchErrorsContractBackend{err: sentinel}, []demoOperation{{data: []byte{1}}}, sentinel, []string{"write"}},
		{"discard-error", &TestDemoBatchErrorsContractDiscard{TestDemoBatchErrorsContractBackend: &TestDemoBatchErrorsContractBackend{}, derr: sentinel}, []demoOperation{{length: 1}}, sentinel, []string{"discard"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := demoPhase{Name: "keep", CPUUserNS: 17, Write: demoLatency{Calls: 99}}
			before := p
			defer func() {
				if v := recover(); v != nil {
					t.Fatalf("batch panicked: %v", v)
				}
			}()
			e := applyDemoBatch(tc.b, tc.ops, &p)
			if !errors.Is(e, tc.want) || !strings.Contains(e.Error(), "0") {
				t.Fatalf("indexed error=%v want %v", e, tc.want)
			}
			if !reflect.DeepEqual(p, before) {
				t.Fatal("failed batch published partial metrics")
			}
			var calls []string
			switch b := tc.b.(type) {
			case *TestDemoBatchErrorsContractBackend:
				calls = b.calls
			case *TestDemoBatchErrorsContractDiscard:
				calls = b.calls
			}
			if !reflect.DeepEqual(calls, tc.trace) {
				t.Fatal(calls, tc.trace)
			}
		})
	}
	b := &TestDemoBatchErrorsContractDiscard{TestDemoBatchErrorsContractBackend: &TestDemoBatchErrorsContractBackend{n: 1}}
	var p demoPhase
	if e := applyDemoBatch(b, []demoOperation{{data: []byte{1}}, {length: 2}}, &p); e != nil || p.Write.Calls != 1 || p.Discard.Calls != 1 {
		t.Fatal(e, p)
	}
	var empty demoPhase
	if e := applyDemoBatch(b, nil, &empty); e != nil || empty.Write.Calls != 0 || empty.Discard.Calls != 0 {
		t.Fatal(e, empty)
	}
}
