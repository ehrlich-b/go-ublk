package main

import (
	"errors"
	"os"
	"testing"
)

func TestCaptureInputValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		views  func(*snapshotBackend, *snapshotBackend, *snapshotBackend) []namedView
		want   string
		closed bool
	}{
		{"nil views", func(_, _, _ *snapshotBackend) []namedView { return nil }, "no views to capture", false},
		{"empty views", func(_, _, _ *snapshotBackend) []namedView { return []namedView{} }, "no views to capture", false},
		{"different families", func(a, _, other *snapshotBackend) []namedView {
			return []namedView{{"root", a}, {"other", other}}
		}, "views must share a page store", false},
		{"closed second view", func(a, child, _ *snapshotBackend) []namedView {
			return []namedView{{"root", a}, {"child", child}}
		}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, other := newDisk(), newDisk()
			t.Cleanup(func() { _ = a.Close() })
			t.Cleanup(func() { _ = other.Close() })
			if _, err := a.WriteAt([]byte{1}, 0); err != nil {
				t.Fatal(err)
			}
			if _, err := other.WriteAt([]byte{2}, 0); err != nil {
				t.Fatal(err)
			}
			child, err := a.fork()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = child.Close() })
			if tc.closed {
				if err := child.Close(); err != nil {
					t.Fatal(err)
				}
			}
			beforeA, beforeOther := a.store.allocation(), other.store.allocation()
			_, err = capture(tc.views(a, child, other))
			if tc.closed {
				if !errors.Is(err, os.ErrClosed) {
					t.Fatalf("capture error = %v, want os.ErrClosed", err)
				}
			} else if err == nil || err.Error() != tc.want {
				t.Fatalf("capture error = %v, want %q", err, tc.want)
			}
			if after := a.store.allocation(); after != beforeA {
				t.Errorf("root allocation changed: %+v -> %+v", beforeA, after)
			}
			if after := other.store.allocation(); after != beforeOther {
				t.Errorf("other allocation changed: %+v -> %+v", beforeOther, after)
			}
			if got, err := capture([]namedView{{"root", a}}); err != nil || len(got.Views) != 1 || got.Views[0].Name != "root" {
				t.Fatalf("capture after rejection: %+v, error %v", got, err)
			}
		})
	}

	t.Run("valid small sets", func(t *testing.T) {
		a := newDisk()
		t.Cleanup(func() { _ = a.Close() })
		child, err := a.fork()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = child.Close() })
		for _, tc := range []struct {
			name  string
			views []namedView
		}{
			{"one", []namedView{{"root", a}}},
			{"two", []namedView{{"root", a}, {"fork", child}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got, err := capture(tc.views)
				if err != nil {
					t.Fatal(err)
				}
				if len(got.Views) != len(tc.views) || len(got.Comparisons) != len(tc.views)-1 {
					t.Fatalf("receipt has %d views and %d comparisons", len(got.Views), len(got.Comparisons))
				}
				for i, view := range tc.views {
					if got.Views[i].Name != view.name {
						t.Errorf("view %d name = %q, want %q", i, got.Views[i].Name, view.name)
					}
				}
				if len(tc.views) == 2 && (got.Comparisons[0].Left != "root" || got.Comparisons[0].Right != "fork") {
					t.Errorf("comparison labels = %q -> %q", got.Comparisons[0].Left, got.Comparisons[0].Right)
				}
			})
		}
	})
}
