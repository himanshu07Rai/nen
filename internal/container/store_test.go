package container

import (
	"os"
	"testing"
	"time"
)

func TestStoreRoundTrip(t *testing.T) {
	st := NewStore(t.TempDir())
	want := State{
		ID:        "web-1",
		Spec:      Spec{ID: "web-1", Rootfs: "/r", Command: []string{"/bin/sh"}},
		Status:    StatusRunning,
		PID:       4242,
		CreatedAt: time.Unix(1000, 0).UTC(),
	}
	if err := st.Save(want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := st.Load("web-1")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.PID != 4242 || got.Status != StatusRunning || got.Spec.Rootfs != "/r" {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}

func TestStoreLoadMissing(t *testing.T) {
	st := NewStore(t.TempDir())
	if _, err := st.Load("nope"); !os.IsNotExist(err) {
		t.Fatalf("want IsNotExist, got %v", err)
	}
}

func TestStoreListSortedByCreated(t *testing.T) {
	st := NewStore(t.TempDir())
	for i, id := range []string{"b-2", "a-1", "c-3"} {
		if err := st.Save(State{ID: id, CreatedAt: time.Unix(int64(2000+i), 0).UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := st.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 3 || list[0].ID != "b-2" || list[2].ID != "c-3" {
		t.Fatalf("unexpected order: %+v", list)
	}
}

func TestStoreDelete(t *testing.T) {
	st := NewStore(t.TempDir())
	if err := st.Save(State{ID: "x-1"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Delete("x-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := st.Load("x-1"); !os.IsNotExist(err) {
		t.Fatalf("want IsNotExist after delete, got %v", err)
	}
}
