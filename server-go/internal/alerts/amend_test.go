// amend_test.go — AmendWhere: corrección en sitio de alertas activas.
package alerts

import (
	"testing"
	"time"
)

const amendMAC = "11:22:33:44:55:66"

func amendEvent(id string) AlertEvent {
	return AlertEvent{
		ID: id, Category: CatClients, Severity: "warn", Urgent: true,
		Title: "t " + id, Description: "antes", Type: "unknown-device",
		Vars: map[string]string{"mac": amendMAC},
		Time: "just now", Ts: 1000, RouterID: "living",
	}
}

func matchAll(AlertEvent) bool { return true }

// setName es un amend que añade un nombre y devuelve la descripción nueva.
func setName(vars map[string]string) string {
	vars["name"] = "phone"
	return "después"
}

func TestAmendWhereChangesDescriptionAndVars(t *testing.T) {
	e := New(nil, nil)
	e.Emit(amendEvent("a"))
	old := e.List()[0]

	n := e.AmendWhere(func(ev AlertEvent) bool { return ev.Vars["mac"] == amendMAC }, setName)
	if n != 1 {
		t.Fatalf("enmendadas: %d, esperaba 1", n)
	}
	got := e.List()[0]
	if got.Description != "después" || got.Vars["name"] != "phone" {
		t.Fatalf("no se enmendó: %+v", got)
	}
	if _, ok := old.Vars["name"]; ok {
		t.Fatal("el evento anterior mutó por aliasing de Vars")
	}
}

func TestAmendWhereKeepsTsReadAndPosition(t *testing.T) {
	e := New(nil, nil)
	e.Emit(amendEvent("a"))
	b := amendEvent("b")
	b.Vars = map[string]string{"mac": "AA:BB:CC:DD:EE:FF"}
	b.Ts = 2000
	e.Emit(b)
	e.MarkRead("a")
	before := e.List()

	e.AmendWhere(func(ev AlertEvent) bool { return ev.ID == "a" }, setName)

	after := e.List()
	if len(after) != len(before) {
		t.Fatalf("alertas: %d, esperaba %d", len(after), len(before))
	}
	for i := range before {
		if after[i].ID != before[i].ID {
			t.Fatalf("posición %d: %s, esperaba %s", i, after[i].ID, before[i].ID)
		}
	}
	if a := after[len(after)-1]; a.ID != "a" || a.Ts != 1000 || !a.Read || a.Description != "después" {
		t.Fatalf("ts/leído/descripción: %+v", a)
	}
}

func TestAmendWhereDoesNotNotify(t *testing.T) {
	spy := &spyNotifier{}
	e := New(nil, spy)
	e.Emit(amendEvent("a"))
	antes := len(spy.got)
	e.AmendWhere(matchAll, setName)
	if len(spy.got) != antes {
		t.Fatalf("notificaciones: %d, esperaba %d (no debe avisar de nuevo)", len(spy.got), antes)
	}
}

func TestAmendWhereOnChange(t *testing.T) {
	e := New(nil, nil)
	e.Emit(amendEvent("a"))
	calls := 0
	e.SetOnChange(func() { calls++ })
	e.AmendWhere(func(AlertEvent) bool { return false }, setName)
	if calls != 0 {
		t.Fatalf("sin coincidencias no debe disparar OnChange: %d", calls)
	}
	e.AmendWhere(matchAll, setName)
	if calls != 1 {
		t.Fatalf("OnChange: %d llamadas, esperaba 1", calls)
	}
}

func TestAmendWhereSkipsResolved(t *testing.T) {
	e := New(nil, nil)
	e.Emit(amendEvent("a"))
	e.mu.Lock()
	e.list[0].ResolvedTs = 5
	e.mu.Unlock()
	n := e.AmendWhere(matchAll, setName)
	if n != 0 || e.List()[0].Description != "antes" {
		t.Fatalf("una alerta resuelta no debe enmendarse (n=%d)", n)
	}
}

func TestAmendWherePersists(t *testing.T) {
	dir := t.TempDir()
	e1 := newPersistTestEngine(t, dir, false)
	ev := amendEvent("a")
	ev.Ts = time.Now().Unix() // un ts antiguo lo podaría la retención al recargar
	e1.Emit(ev)
	e1.MarkRead("a")
	e1.AmendWhere(matchAll, setName)

	e2 := newPersistTestEngine(t, dir, false)
	list := e2.List()
	if len(list) != 1 {
		t.Fatalf("alertas tras recargar: %d, esperaba 1", len(list))
	}
	if got := list[0]; got.Description != "después" || got.Vars["name"] != "phone" || !got.Read {
		t.Fatalf("la enmienda o el leído no se persistieron: %+v", got)
	}
}

func TestAmendWhereNilVars(t *testing.T) {
	e := New(nil, nil)
	ev := amendEvent("a")
	ev.Vars = nil
	e.Emit(ev)
	n := e.AmendWhere(matchAll, setName)
	if n != 1 || e.List()[0].Vars["name"] != "phone" {
		t.Fatalf("enmendadas: %d, vars: %+v, esperaba 1 con name", n, e.List()[0].Vars)
	}
}

func TestAmendWhereNoChange(t *testing.T) {
	e := New(nil, nil)
	e.Emit(amendEvent("a"))
	calls := 0
	e.SetOnChange(func() { calls++ })
	n := e.AmendWhere(matchAll, func(vars map[string]string) string {
		vars["mac"] = amendMAC // mismo valor
		return "antes"
	})
	if n != 0 || calls != 0 {
		t.Fatalf("enmendadas: %d, OnChange: %d, esperaba 0 y 0", n, calls)
	}
}
