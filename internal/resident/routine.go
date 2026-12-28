package resident

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gilvan-Borges/HiveMind/internal/atomicx"
)

const (
	routinesFileName      = "routines.json"
	maxRoutineTextBytes   = 4 << 10
	maxRoutineTurnsPerDay = 20
)

var routinesMu sync.Mutex

// Routine is a structured schedule. It has no shell command field.
type Routine struct {
	ID         string    `json:"id"`
	Expr       string    `json:"expr"`
	Timezone   string    `json:"timezone,omitempty"`
	Text       string    `json:"text"`
	Workstream string    `json:"workstream,omitempty"`
	Classes    []string  `json:"classes,omitempty"`
	Enabled    bool      `json:"enabled"`
	LoopID     string    `json:"loopId,omitempty"`
	Workspace  string    `json:"workspace,omitempty"`
	LastFired  time.Time `json:"lastFired,omitempty"`
	Day        string    `json:"day,omitempty"`
	DayTurns   int       `json:"dayTurns,omitempty"`
}

type routineFile struct {
	Version  int       `json:"version"`
	Routines []Routine `json:"routines"`
}

func routinesPath(baseDir string) string {
	return filepath.Join(baseDir, routinesFileName)
}

// LoadRoutines reads routines.json. A missing file is an empty list.
func LoadRoutines(baseDir string) ([]Routine, error) {
	data, err := os.ReadFile(routinesPath(baseDir))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var f routineFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("routines.json inválido: %w", err)
	}
	return f.Routines, nil
}

func writeRoutines(baseDir string, list []Routine) error {
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(routineFile{Version: 1, Routines: list}, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return atomicx.WriteFile(routinesPath(baseDir), raw, 0o600)
}

// ValidateRoutine rejects shell commands, wildcards and unknown classes.
func ValidateRoutine(rt Routine) (Routine, error) {
	rt.Expr = strings.TrimSpace(rt.Expr)
	rt.Text = strings.TrimSpace(rt.Text)
	rt.Timezone = strings.TrimSpace(rt.Timezone)
	rt.Workstream = SanitizeWorkstream(rt.Workstream)
	rt.LoopID = strings.TrimSpace(rt.LoopID)
	rt.Workspace = strings.TrimSpace(rt.Workspace)
	if rt.LoopID != "" && strings.ContainsAny(rt.LoopID, `/\`) {
		return Routine{}, fmt.Errorf("id de loop inválido")
	}
	if _, err := parseCron(rt.Expr); err != nil {
		return Routine{}, err
	}
	if rt.Text == "" {
		return Routine{}, fmt.Errorf("texto da rotina vazio")
	}
	if len(rt.Text) > maxRoutineTextBytes {
		return Routine{}, fmt.Errorf("texto da rotina acima de 4 KiB")
	}
	if cronLooksLikeShell(map[string]any{"text": rt.Text, "expr": rt.Expr}) {
		return Routine{}, fmt.Errorf("rotina não aceita comando de shell")
	}
	if rt.Timezone != "" {
		if _, err := loadZone(rt.Timezone); err != nil {
			return Routine{}, fmt.Errorf("fuso inválido")
		}
	}
	classes, err := parseClassList(rt.Classes)
	if err != nil {
		return Routine{}, err
	}
	rt.Classes = tiersToStrings(classes)
	return rt, nil
}

// SaveRoutine inserts or replaces a routine by id. The caller already approved.
func SaveRoutine(baseDir string, rt Routine) (Routine, error) {
	routinesMu.Lock()
	defer routinesMu.Unlock()
	clean, err := ValidateRoutine(rt)
	if err != nil {
		return Routine{}, err
	}
	list, err := LoadRoutines(baseDir)
	if err != nil {
		return Routine{}, err
	}
	if clean.ID == "" {
		clean.ID = newShortID("rt")
	}
	replaced := false
	for i := range list {
		if list[i].ID == clean.ID {
			clean.LastFired = list[i].LastFired
			clean.Day = list[i].Day
			clean.DayTurns = list[i].DayTurns
			list[i] = clean
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, clean)
	}
	if err := writeRoutines(baseDir, list); err != nil {
		return Routine{}, err
	}
	return clean, nil
}

// DeleteRoutine removes one routine by id.
func DeleteRoutine(baseDir, id string) error {
	routinesMu.Lock()
	defer routinesMu.Unlock()
	id = strings.TrimSpace(id)
	list, err := LoadRoutines(baseDir)
	if err != nil {
		return err
	}
	next := list[:0]
	for _, rt := range list {
		if rt.ID != id {
			next = append(next, rt)
		}
	}
	return writeRoutines(baseDir, next)
}

// SetRoutineEnabled pauses or resumes one routine.
func SetRoutineEnabled(baseDir, id string, enabled bool) error {
	routinesMu.Lock()
	defer routinesMu.Unlock()
	list, err := LoadRoutines(baseDir)
	if err != nil {
		return err
	}
	found := false
	for i := range list {
		if list[i].ID == id {
			list[i].Enabled = enabled
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("rotina não encontrada")
	}
	return writeRoutines(baseDir, list)
}

// zoneCache guarda os fusos já carregados: time.LoadLocation relê a base de
// fusos do disco a cada chamada.
var zoneCache sync.Map // nome -> *time.Location

func loadZone(name string) (*time.Location, error) {
	if v, ok := zoneCache.Load(name); ok {
		return v.(*time.Location), nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, err
	}
	zoneCache.Store(name, loc)
	return loc, nil
}

func (rt Routine) location() *time.Location {
	if rt.Timezone != "" {
		if loc, err := loadZone(rt.Timezone); err == nil {
			return loc
		}
	}
	return time.Local
}

const routineDayLayout = "2006-01-02"

// cappedOn reports whether the routine already used every turn of that day.
func (rt Routine) cappedOn(day string) bool {
	return rt.Day == day && rt.DayTurns >= maxRoutineTurnsPerDay
}

// nextRun é o próximo disparo da rotina; no passado quando ela está atrasada.
// first é a referência de uma rotina que nunca disparou. Quando o último dia
// ativo bateu o teto, os horários restantes daquele dia são descartados: a
// contagem recomeça na primeira ocorrência do dia local seguinte.
func (rt Routine) nextRun(loc *time.Location, first time.Time) (time.Time, error) {
	from := rt.LastFired
	if from.IsZero() {
		from = first
	}
	if rt.cappedOn(rt.Day) {
		if start, ok := startOfNextDay(rt.Day, loc); ok {
			if eve := start.Add(-time.Minute); eve.After(from) {
				from = eve
			}
		}
	}
	return NextCron(rt.Expr, loc, from)
}

// startOfNextDay devolve o primeiro instante do dia seguinte a day em loc.
func startOfNextDay(day string, loc *time.Location) (time.Time, bool) {
	d, err := time.ParseInLocation(routineDayLayout, day, time.UTC)
	if err != nil {
		return time.Time{}, false
	}
	t := time.Date(d.Year(), d.Month(), d.Day()+1, 0, 0, 0, 0, loc)
	// Onde o horário de verão começa à meia-noite, 00:00 não existe e
	// time.Date pode cair ainda no dia anterior. O limite de dois dias evita um
	// laço infinito com uma data absurda em routines.json (depois de 9999 a
	// comparação de texto deixa de valer).
	for i := 0; i < 96; i++ {
		if t.Format(routineDayLayout) > day {
			return t, true
		}
		t = t.Add(30 * time.Minute)
	}
	return time.Time{}, false
}

// ClaimDue marks at most one enabled routine whose next fire is at or before now.
// A second call with the same now returns nothing. The daily cap is 20 turns.
func ClaimDue(baseDir string, now time.Time) (Routine, bool, error) {
	routinesMu.Lock()
	defer routinesMu.Unlock()
	list, err := LoadRoutines(baseDir)
	if err != nil {
		return Routine{}, false, err
	}
	var picked int = -1
	var pickedAt time.Time
	for i := range list {
		rt := list[i]
		if !rt.Enabled {
			continue
		}
		loc := rt.location()
		if rt.cappedOn(now.In(loc).Format(routineDayLayout)) {
			continue
		}
		next, err := rt.nextRun(loc, now.Add(-time.Minute))
		if err != nil || next.After(now) {
			continue
		}
		if picked < 0 || next.Before(pickedAt) {
			picked = i
			pickedAt = next
		}
	}
	if picked < 0 {
		return Routine{}, false, nil
	}
	day := now.In(list[picked].location()).Format(routineDayLayout)
	if list[picked].Day != day {
		list[picked].DayTurns = 0
		list[picked].Day = day
	}
	list[picked].DayTurns++
	list[picked].LastFired = now
	claimed := list[picked]
	if err := writeRoutines(baseDir, list); err != nil {
		return Routine{}, false, err
	}
	return claimed, true, nil
}

// NarrowTiers parses a manifest that can only restrict classes.
func NarrowTiers(in []string) ([]Tier, error) {
	return parseClassList(in)
}

func parseClassList(in []string) ([]Tier, error) {
	if len(in) == 0 {
		return nil, nil
	}
	var out []Tier
	seen := map[Tier]bool{}
	for _, raw := range in {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" {
			continue
		}
		if s == "*" {
			return nil, fmt.Errorf("curinga de classe não é aceito")
		}
		t := Tier(s)
		switch t {
		case TierRead, TierWrite, TierExec, TierNetwork, TierCredentials, TierDestructive:
		default:
			return nil, fmt.Errorf("classe desconhecida %q", s)
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out, nil
}

func tiersToStrings(in []Tier) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	for i, t := range in {
		out[i] = string(t)
	}
	return out
}

func tierAllowed(list []Tier, t Tier) bool {
	if len(list) == 0 {
		return true
	}
	for _, item := range list {
		if item == t {
			return true
		}
	}
	return false
}

// Scheduler sleeps until the next routine. It does not tick once a second.
type Scheduler struct {
	BaseDir string
	Now     func() time.Time
	OnFire  func(Routine)
	mu      sync.Mutex
	timer   *time.Timer
	stopped bool
}

// NewScheduler builds a scheduler. OnFire runs on the timer goroutine.
func NewScheduler(baseDir string, onFire func(Routine)) *Scheduler {
	return &Scheduler{BaseDir: baseDir, OnFire: onFire, Now: time.Now}
}

// claimRetryDelay espaça a nova tentativa quando não dá para gravar o disparo
// (disco cheio, por exemplo): a rotina continua vencida até conseguir.
const claimRetryDelay = time.Minute

// Arm recomputes the next timer from disk. No routines means no timer.
func (s *Scheduler) Arm() {
	s.arm(time.Second)
}

func (s *Scheduler) arm(minDelay time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	when, ok := s.nextLocked()
	if !ok {
		return
	}
	d := when.Sub(s.now())
	if d < minDelay {
		d = minDelay
	}
	s.timer = time.AfterFunc(d, s.fire)
}

// Stop cancels the pending timer.
func (s *Scheduler) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Scheduler) nextLocked() (time.Time, bool) {
	list, err := LoadRoutines(s.BaseDir)
	if err != nil || len(list) == 0 {
		return time.Time{}, false
	}
	now := s.now()
	var best time.Time
	found := false
	for _, rt := range list {
		if !rt.Enabled {
			continue
		}
		// Uma rotina atrasada continua no passado de propósito (dispara já);
		// a que bateu o teto do dia só volta a contar no dia seguinte. Antes
		// ela também ficava no passado e o timer acordava a cada segundo.
		next, err := rt.nextRun(rt.location(), now)
		if err != nil {
			continue
		}
		if !found || next.Before(best) {
			best = next
			found = true
		}
	}
	return best, found
}

func (s *Scheduler) fire() {
	rt, ok, err := ClaimDue(s.BaseDir, s.now())
	if err != nil {
		s.arm(claimRetryDelay)
		return
	}
	if ok && s.OnFire != nil {
		s.OnFire(rt)
	}
	s.Arm()
}
