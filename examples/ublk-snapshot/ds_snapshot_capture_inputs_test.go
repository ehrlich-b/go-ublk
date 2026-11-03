package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
)

func TestDsSnapshotCaptureInputs(t *testing.T) {
	type storeState struct {
		allocation allocation
		refs       map[*page]int
	}
	snapshotStore := func(store *pageStore) storeState {
		store.mu.Lock()
		defer store.mu.Unlock()
		refs := make(map[*page]int, len(store.refs))
		for payload, count := range store.refs {
			refs[payload] = count
		}
		return storeState{allocation: store.allocationLocked(), refs: refs}
	}
	assertStore := func(t *testing.T, label string, store *pageStore, want storeState) {
		t.Helper()
		got := snapshotStore(store)
		if got.allocation != want.allocation || !reflect.DeepEqual(got.refs, want.refs) {
			t.Fatalf("%s changed: allocation %+v -> %+v, refs %v -> %v",
				label, want.allocation, got.allocation, want.refs, got.refs)
		}
	}
	type family struct {
		views  []namedView
		stores []*pageStore
	}
	newFamily := func(t *testing.T) family {
		t.Helper()
		root := newDisk()
		t.Cleanup(func() { _ = root.Close() })
		if _, err := root.WriteAt(bytes.Repeat([]byte{0x5a}, pageSize), 3*pageSize); err != nil {
			t.Fatal(err)
		}
		b, err := root.fork()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = b.Close() })
		c, err := root.fork()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		if _, err := b.WriteAt([]byte{1}, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := c.WriteAt([]byte{2}, 0); err != nil {
			t.Fatal(err)
		}
		return family{
			views:  []namedView{{"A", root}, {"B", b}, {"C", c}},
			stores: []*pageStore{root.store},
		}
	}

	t.Run("normal three-view family", func(t *testing.T) {
		base := newFamily(t)
		got, err := capture(base.views)
		if err != nil {
			t.Fatal(err)
		}
		wantNames := []string{"A", "B", "C"}
		var names []string
		for _, view := range got.Views {
			names = append(names, view.Name)
		}
		if !reflect.DeepEqual(names, wantNames) {
			t.Fatalf("view names = %v, want %v", names, wantNames)
		}
		wantComparisons := [][2]string{{"A", "B"}, {"A", "C"}, {"B", "C"}}
		if len(got.Comparisons) != len(wantComparisons) {
			t.Fatalf("comparisons = %+v, want %d", got.Comparisons, len(wantComparisons))
		}
		for index, want := range wantComparisons {
			if got.Comparisons[index].Left != want[0] || got.Comparisons[index].Right != want[1] {
				t.Fatalf("comparison %d = %q -> %q, want %q -> %q", index,
					got.Comparisons[index].Left, got.Comparisons[index].Right, want[0], want[1])
			}
		}
	})

	t.Run("nil and empty input", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			views []namedView
		}{
			{"nil", nil},
			{"empty", []namedView{}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				base := newFamily(t)
				before := snapshotStore(base.stores[0])
				if _, err := capture(tc.views); err == nil || err.Error() != "no views to capture" {
					t.Fatalf("capture error = %v, want %q", err, "no views to capture")
				}
				assertStore(t, "root", base.stores[0], before)
				if _, err := capture(base.views); err != nil {
					t.Fatalf("capture after refusal: %v", err)
				}
			})
		}
	})

	t.Run("invalid entry at every position", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			build func(*testing.T, family, int) ([]namedView, []*pageStore, string)
		}{
			{
				name: "nil view",
				build: func(t *testing.T, base family, position int) ([]namedView, []*pageStore, string) {
					views := append([]namedView(nil), base.views...)
					views[position].view = nil
					return views, base.stores, fmt.Sprintf("view %d is nil", position)
				},
			},
			{
				name: "nil store",
				build: func(t *testing.T, base family, position int) ([]namedView, []*pageStore, string) {
					views := append([]namedView(nil), base.views...)
					views[position].view = &snapshotBackend{}
					return views, base.stores, fmt.Sprintf("view %d has no page store", position)
				},
			},
			{
				name: "empty name",
				build: func(t *testing.T, base family, position int) ([]namedView, []*pageStore, string) {
					views := append([]namedView(nil), base.views...)
					views[position].name = ""
					return views, base.stores, fmt.Sprintf("view %d has an empty name", position)
				},
			},
			{
				name: "repeated name",
				build: func(t *testing.T, base family, position int) ([]namedView, []*pageStore, string) {
					views := append([]namedView(nil), base.views...)
					views[position].name = views[(position+1)%len(views)].name
					seen := make(map[string]struct{}, len(views))
					for index, view := range views {
						if _, exists := seen[view.name]; exists {
							return views, base.stores, fmt.Sprintf("view %d repeats name %q", index, view.name)
						}
						seen[view.name] = struct{}{}
					}
					t.Fatal("repeated name fixture has no duplicate")
					return nil, nil, ""
				},
			},
			{
				name: "mixed stores",
				build: func(t *testing.T, base family, position int) ([]namedView, []*pageStore, string) {
					other := newDisk()
					t.Cleanup(func() { _ = other.Close() })
					if _, err := other.WriteAt([]byte{0xa5}, 0); err != nil {
						t.Fatal(err)
					}
					views := append([]namedView(nil), base.views...)
					views[position].view = other
					stores := append(append([]*pageStore(nil), base.stores...), other.store)
					return views, stores, "views must share a page store"
				},
			},
		} {
			for position := 0; position < 3; position++ {
				tc, position := tc, position
				t.Run(fmt.Sprintf("%s/position-%d", tc.name, position), func(t *testing.T) {
					base := newFamily(t)
					views, stores, want := tc.build(t, base, position)
					before := make([]storeState, len(stores))
					for index, store := range stores {
						before[index] = snapshotStore(store)
					}
					if _, err := capture(views); err == nil || err.Error() != want {
						t.Fatalf("capture error = %v, want %q", err, want)
					}
					for index, store := range stores {
						assertStore(t, fmt.Sprintf("store %d", index), store, before[index])
					}
					got, err := capture(base.views)
					if err != nil {
						t.Fatalf("capture after refusal: %v", err)
					}
					if len(got.Views) != len(base.views) {
						t.Fatalf("capture after refusal has %d views, want %d", len(got.Views), len(base.views))
					}
				})
			}
		}
	})

	t.Run("closed view at every position", func(t *testing.T) {
		for position := 0; position < 3; position++ {
			position := position
			t.Run(fmt.Sprintf("position-%d", position), func(t *testing.T) {
				base := newFamily(t)
				if err := base.views[position].view.Close(); err != nil {
					t.Fatal(err)
				}
				before := snapshotStore(base.stores[0])
				if _, err := capture(base.views); !errors.Is(err, os.ErrClosed) {
					t.Fatalf("capture error = %v, want %v", err, os.ErrClosed)
				}
				assertStore(t, "root", base.stores[0], before)
				remaining := make([]namedView, 0, len(base.views)-1)
				for index, view := range base.views {
					if index != position {
						remaining = append(remaining, view)
					}
				}
				if _, err := capture(remaining); err != nil {
					t.Fatalf("capture after refusal: %v", err)
				}
			})
		}
	})
}
