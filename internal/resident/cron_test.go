package resident

import (
	"fmt"
	"math/rand"
	"testing"
	"time"
	_ "time/tzdata"
)

// nextCronByMinute é a busca minuto a minuto, usada como referência.
func nextCronByMinute(f cronFields, loc *time.Location, from time.Time) (time.Time, bool) {
	cur := from.In(loc).Truncate(time.Minute).Add(time.Minute)
	limit := cur.Add(366 * 24 * time.Hour)
	for ; !cur.After(limit); cur = cur.Add(time.Minute) {
		if f.min[cur.Minute()] && f.hour[cur.Hour()] && f.matchDay(cur) {
			return cur, true
		}
	}
	return time.Time{}, false
}

func TestNextCronMatchesMinuteByMinuteSearch(t *testing.T) {
	// Chatham muda de fuso no meio da hora e Lord Howe muda só 30 minutos.
	zones := []string{"UTC", "America/Sao_Paulo", "America/New_York", "Asia/Kolkata", "Pacific/Chatham", "Australia/Lord_Howe"}
	rng := rand.New(rand.NewSource(7))
	pick := func(options ...string) string { return options[rng.Intn(len(options))] }
	for _, name := range zones {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		// Um começo a cada poucos dias cobre as duas mudanças de fuso do ano.
		for day := 0; day < 366; day += 3 {
			from := time.Date(2026, 1, 1, 0, 0, 0, 0, loc).AddDate(0, 0, day).
				Add(time.Duration(rng.Intn(24*3600)) * time.Second)
			expr := fmt.Sprintf("%s %s %s %s %s",
				pick("*", "0", "*/15", fmt.Sprint(rng.Intn(60)), "50,59"),
				pick("*", "2", "3", "*/6", fmt.Sprint(rng.Intn(24))),
				pick("*", "*", "*", "1", "31", "10-20"),
				pick("*", "*", "*", "4", "9-11"),
				pick("*", "*", "0", "7", "1-5"))
			fields, err := parseCron(expr)
			if err != nil {
				t.Fatal(err)
			}
			want, ok := nextCronByMinute(fields, loc, from)
			got, err := NextCron(expr, loc, from)
			if ok != (err == nil) || !got.Equal(want) {
				t.Fatalf("%s em %s a partir de %s: got %v (%v), want %v", expr, name, from, got, err, want)
			}
		}
	}
}

func TestNextCronAcrossClockChange(t *testing.T) {
	for _, name := range []string{"Pacific/Chatham", "Australia/Lord_Howe", "America/New_York"} {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		// Acha cada mudança de fuso do ano e busca em volta dela.
		cur := time.Date(2026, 1, 1, 0, 0, 0, 0, loc)
		changes := 0
		for i := 0; i < 366*24*4; i++ {
			next := cur.Add(15 * time.Minute)
			_, a := cur.Zone()
			_, b := next.Zone()
			if a != b {
				changes++
				for m := -150; m <= 90; m += 7 {
					from := next.Add(time.Duration(m) * time.Minute)
					for hour := 0; hour <= 4; hour++ {
						for _, minute := range []int{0, 20, 50} {
							expr := fmt.Sprintf("%d %d * * *", minute, hour)
							fields, _ := parseCron(expr)
							want, _ := nextCronByMinute(fields, loc, from)
							if got, err := NextCron(expr, loc, from); err != nil || !got.Equal(want) {
								t.Fatalf("%s em %s a partir de %s: got %v (%v), want %v", expr, name, from, got, err, want)
							}
						}
					}
				}
			}
			cur = next
		}
		if changes != 2 {
			t.Fatalf("%s: %d mudanças de fuso, esperava 2", name, changes)
		}
	}
}

func TestNextCronWithoutOccurrence(t *testing.T) {
	if _, err := NextCron("0 0 31 2 *", time.UTC, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); err == nil {
		t.Fatal("31 de fevereiro deveria falhar")
	}
}

func BenchmarkNextCron(b *testing.B) {
	from := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for _, expr := range []string{"0 9 * * 1-5", "0 0 1 1 *", "0 0 31 2 *"} {
		b.Run(expr, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				_, _ = NextCron(expr, time.UTC, from)
			}
		})
	}
}
