package ublk_test

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"sort"
	"strings"
	"syscall"
	"testing"

	ublk "ublk.ehrlich.dev/go-ublk"
)

var errorReference = []struct {
	name         string
	code         ublk.UblkErrorCode
	sentinel     error
	sentinelName string
}{
	{"ErrCodeNotImplemented", ublk.ErrCodeNotImplemented, ublk.ErrNotImplemented, "ErrNotImplemented"},
	{"ErrCodeDeviceNotFound", ublk.ErrCodeDeviceNotFound, ublk.ErrDeviceNotFound, "ErrDeviceNotFound"},
	{"ErrCodeDeviceBusy", ublk.ErrCodeDeviceBusy, ublk.ErrDeviceBusy, "ErrDeviceBusy"},
	{"ErrCodeInvalidParameters", ublk.ErrCodeInvalidParameters, ublk.ErrInvalidParameters, "ErrInvalidParameters"},
	{"ErrCodeKernelNotSupported", ublk.ErrCodeKernelNotSupported, ublk.ErrKernelNotSupported, "ErrKernelNotSupported"},
	{"ErrCodePermissionDenied", ublk.ErrCodePermissionDenied, ublk.ErrPermissionDenied, "ErrPermissionDenied"},
	{"ErrCodeInsufficientMemory", ublk.ErrCodeInsufficientMemory, ublk.ErrInsufficientMemory, "ErrInsufficientMemory"},
	{"ErrCodeIOError", ublk.ErrCodeIOError, ublk.ErrIOError, "ErrIOError"},
	{"ErrCodeTimeout", ublk.ErrCodeTimeout, ublk.ErrTimeout, "ErrTimeout"},
	{"ErrCodeDeviceOffline", ublk.ErrCodeDeviceOffline, ublk.ErrDeviceOffline, "ErrDeviceOffline"},
}

func TestErrorReference(t *testing.T) {
	// Parse all non-test Go files so a newly declared code cannot be omitted.
	files, err := parser.ParseDir(token.NewFileSet(), ".", func(info os.FileInfo) bool { return !strings.HasSuffix(info.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	var declared, checked []string
	for _, pkg := range files {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok || gen.Tok != token.CONST {
					continue
				}
				for _, spec := range gen.Specs {
					for _, name := range spec.(*ast.ValueSpec).Names {
						if strings.HasPrefix(name.Name, "ErrCode") {
							declared = append(declared, name.Name)
						}
					}
				}
			}
		}
	}
	for _, c := range errorReference {
		checked = append(checked, c.name)
		err := ublk.NewError("reference", c.code, "context")
		if !ublk.IsCode(err, c.code) || !errors.Is(err, c.sentinel) {
			t.Errorf("%s does not match its sentinel", c.name)
		}
		var sentinel *ublk.Error
		if !errors.As(c.sentinel, &sentinel) || sentinel.Code != c.code {
			t.Errorf("%s has wrong code", c.sentinelName)
		}
	}
	sort.Strings(declared)
	sort.Strings(checked)
	if strings.Join(declared, "\n") != strings.Join(checked, "\n") {
		t.Fatalf("declared codes %v differ from checked cases %v", declared, checked)
	}
	busy := ublk.WrapError("open", syscall.EBUSY)
	timeout := ublk.WrapError("wait", syscall.ETIMEDOUT)
	joined := errors.Join(fmt.Errorf("nested: %w", fmt.Errorf("again: %w", busy)), timeout)
	if !ublk.IsCode(joined, ublk.ErrCodeDeviceBusy) || !ublk.IsCode(joined, ublk.ErrCodeTimeout) || !ublk.IsErrno(joined, syscall.ETIMEDOUT) || !errors.Is(joined, ublk.ErrDeviceBusy) || !errors.Is(joined, ublk.ErrTimeout) {
		t.Fatal("joined classification failed")
	}
	if ublk.IsErrno(syscall.EBUSY, syscall.EBUSY) || !errors.Is(syscall.EBUSY, syscall.EBUSY) || ublk.IsCode(nil, ublk.ErrCodeIOError) || ublk.IsErrno(nil, syscall.EBUSY) || ublk.WrapError("nil", nil) != nil {
		t.Fatal("plain errno or nil classification failed")
	}
	outer := &ublk.Error{Code: ublk.ErrCodeIOError, Inner: timeout}
	if ublk.IsCode(outer, ublk.ErrCodeTimeout) || !errors.Is(outer, ublk.ErrTimeout) {
		t.Fatal("first structured error boundary failed")
	}
	if os.Getenv("ERROR_REFERENCE_TABLE") == "1" {
		fmt.Println("REFERENCE_TABLE_BEGIN")
		fmt.Println("| Code | Value | Sentinel |\n| --- | --- | --- |")
		for _, c := range errorReference {
			fmt.Printf("| `%s` | `%s` | `%s` |\n", c.name, c.code, c.sentinelName)
		}
		fmt.Println("REFERENCE_TABLE_END")
	}
}

func Example_errorClassification() {
	err := errors.Join(ublk.WrapError("open", syscall.EBUSY), fmt.Errorf("waiting: %w", ublk.WrapError("wait", syscall.ETIMEDOUT)))
	fmt.Println(ublk.IsCode(err, ublk.ErrCodeDeviceBusy), errors.Is(err, ublk.ErrTimeout))
	fmt.Println(ublk.IsErrno(err, syscall.ETIMEDOUT), errors.Is(err, syscall.ETIMEDOUT))
	// Output:
	// true true
	// true true
}
