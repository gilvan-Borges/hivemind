package resident

import (
	"testing"
	"time"
)

func capRoutine(t *testing.T, dir, expr, zone string, now time.Time) time.Time {
	t.Helper()
	if _, err := SaveRoutine(dir, Routine{ID: "r1", Expr: expr, Timezone: zone, Text: "resumo", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxRoutineTurnsPerDay; i++ {
		if _, ok, err := ClaimDue(dir, now); err != nil || !ok {
			t.Fatalf("disparo %d: ok=%v err=%v", i, ok, err)
		}
		now = now.Add(time.Minute)
	}
	return now
}

func nextOf(t *testing.T, dir string, now time.Time) time.Time {
	t.Helper()
	s := NewScheduler(dir, nil)
	s.Now = func() time.Time { return now }
	s.mu.Lock()
	defer s.mu.Unlock()
	when, ok := s.nextLocked()
	if !ok {
		t.Fatal("sem próximo disparo")
	}
	return when
}

// Uma rotina no teto diário ficava com o próximo disparo no passado e o timer
// acordava a cada segundo até a meia-noite.
func TestSchedulerSleepsUntilNextDayWhenCapped(t *testing.T) {
	dir := t.TempDir()
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Skip("sem base de fusos")
	}
	now := capRoutine(t, dir, "* * * * *", "America/Sao_Paulo", time.Date(2026, 3, 10, 9, 0, 0, 0, loc))
	if _, ok, _ := ClaimDue(dir, now); ok {
		t.Fatal("o teto diário deixou passar mais um disparo")
	}
	midnight := time.Date(2026, 3, 11, 0, 0, 0, 0, loc)
	if got := nextOf(t, dir, now); !got.Equal(midnight) {
		t.Fatalf("próximo disparo %s, queria %s", got, midnight)
	}
	if _, ok, err := ClaimDue(dir, midnight); err != nil || !ok {
		t.Fatalf("a contagem não recomeçou no dia seguinte: ok=%v err=%v", ok, err)
	}
}

// Os horários descartados pelo teto não podem virar um disparo à meia-noite
// numa rotina que só roda de manhã.
func TestCappedRoutineResumesAtItsOwnHours(t *testing.T) {
	dir := t.TempDir()
	now := capRoutine(t, dir, "* 9-10 * * *", "UTC", time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC))
	want := time.Date(2026, 3, 11, 9, 0, 0, 0, time.UTC)
	if got := nextOf(t, dir, now); !got.Equal(want) {
		t.Fatalf("próximo disparo %s, queria %s", got, want)
	}
	if _, ok, _ := ClaimDue(dir, time.Date(2026, 3, 11, 0, 0, 0, 0, time.UTC)); ok {
		t.Fatal("disparou à meia-noite")
	}
	if _, ok, _ := ClaimDue(dir, want); !ok {
		t.Fatal("não disparou no horário do dia seguinte")
	}
}

// Rotina atrasada sem teto (a IDE estava fechada) ainda dispara logo.
func TestOverdueRoutineStillFiresPromptly(t *testing.T) {
	dir := t.TempDir()
	start := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	if _, err := SaveRoutine(dir, Routine{ID: "r1", Expr: "0 9 * * *", Timezone: "UTC", Text: "resumo", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := ClaimDue(dir, start); !ok {
		t.Fatal("primeiro disparo")
	}
	later := start.Add(50 * time.Hour)
	if got := nextOf(t, dir, later); got.After(later) {
		t.Fatalf("rotina atrasada foi adiada para %s", got)
	}
}

func TestStartOfNextDayAcrossMissingMidnight(t *testing.T) {
	// Em São Paulo o horário de verão de 2018 começou à 00:00 de 4 de novembro.
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Skip("sem base de fusos")
	}
	got, ok := startOfNextDay("2018-11-03", loc)
	if !ok || got.Format("2006-01-02 15:04") != "2018-11-04 01:00" {
		t.Fatalf("início do dia: %s", got)
	}
}

// O dia vem de routines.json: uma data no fim da faixa não pode travar o laço.
func TestStartOfNextDayRejectsOutOfRangeDate(t *testing.T) {
	for _, day := range []string{"9999-12-31", "lixo", ""} {
		if got, ok := startOfNextDay(day, time.UTC); ok {
			t.Fatalf("%q devolveu %s", day, got)
		}
	}
}
