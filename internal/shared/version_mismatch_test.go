package shared

import "testing"

func TestVersionMismatchCarriesFoundAndExpected(t *testing.T) {
	m := NewVersionMismatch("BaseHarbor config", 2, 1)
	if m.Found != 2 || m.Expected != 1 {
		t.Fatalf("found/expected not captured: %+v", m)
	}
}

func TestVersionMismatchOlderDirectionNamesFoundAndExpected(t *testing.T) {
	m := NewVersionMismatch("BaseHarbor config", 0, 1)
	got := m.Error()
	for _, want := range []string{"BaseHarbor config version 0", "written by an older BaseHarbor", "supported version is 1"} {
		if !contains(got, want) {
			t.Fatalf("message %q missing %q", got, want)
		}
	}
	if m.NextAction() == "" {
		t.Fatal("older direction must carry a next action")
	}
}

func TestVersionMismatchNewerDirectionNamesFoundAndExpected(t *testing.T) {
	m := NewVersionMismatch("provider registry", 99, 2)
	got := m.Error()
	for _, want := range []string{"provider registry version 99", "written by a newer BaseHarbor", "supported version is 2"} {
		if !contains(got, want) {
			t.Fatalf("message %q missing %q", got, want)
		}
	}
	if got == m.NextAction() {
		t.Fatal("next action must not duplicate the directionless error")
	}
}

func TestIsVersionMismatchUnwrapsChain(t *testing.T) {
	wrapped := &wrapErr{inner: NewVersionMismatch("state", 3, 1)}
	if !IsVersionMismatch(wrapped) {
		t.Fatal("IsVersionMismatch must recognise a wrapped mismatch")
	}
	if IsVersionMismatch(nil) {
		t.Fatal("nil error is not a version mismatch")
	}
	if IsVersionMismatch(errPlain) {
		t.Fatal("a plain error is not a version mismatch")
	}
}

func TestVersionMismatchNextActionReturnsEmptyForNil(t *testing.T) {
	if VersionMismatchNextAction(nil) != "" {
		t.Fatal("nil error yields empty next action")
	}
	if VersionMismatchNextAction(errPlain) != "" {
		t.Fatal("non-mismatch error yields empty next action")
	}
	if VersionMismatchNextAction(&wrapErr{inner: NewVersionMismatch("state", 0, 1)}) == "" {
		t.Fatal("wrapped mismatch yields a next action")
	}
}

func TestNewVersionMismatchRejectsNegative(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("negative version must panic")
		}
	}()
	_ = NewVersionMismatch("state", -1, 1)
}

type wrapErr struct{ inner error }

func (e *wrapErr) Error() string { return e.inner.Error() }
func (e *wrapErr) Unwrap() error { return e.inner }

var errPlain = &plainErr{"plain"}

type plainErr struct{ s string }

func (e *plainErr) Error() string { return e.s }

func contains(haystack, needle string) bool {
	return len(needle) == 0 || (len(haystack) >= len(needle) && indexOf(haystack, needle) >= 0)
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}
