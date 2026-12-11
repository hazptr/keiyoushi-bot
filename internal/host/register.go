package host

import (
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/handler"

	"github.com/hazptr/kei-kun/internal/core"
)

// staged is one module checked by Register but not yet committed.
type staged struct {
	m      *module
	shards int
	subs   []core.Subscription
	cmds   []discord.ApplicationCommandCreate
	routes []handler.Router
	groups []group
}

// group is one command's router group, the module that owns it and what its Mount
// registered.
type group struct {
	owner string
	r     handler.Route
	rec   []recorded
}

// Register adds modules: their subscriptions, commands, components and jobs. It fails, adding
// none of mods, for an invalid or duplicate name, an event the host doesn't support or whose
// intent isn't in Config.Intents, a command path its Mount doesn't handle, reaches through a
// shorter path's handler, or an earlier mount already takes, a command route that would take
// a module's components or modals, and invalid limits or jobs. Call it before Chain and Start.
func (h *Host) Register(mods ...core.Module) error {
	if h.started || h.stopping || h.chain != nil {
		return errors.New("register: call before Chain and Start")
	}
	var all []staged
	routes := h.routes
	groups := h.groups
	names := make(map[string]bool)
	for _, m := range h.mods {
		names[m.name] = true
	}
	for _, mod := range mods {
		s, err := h.stage(mod, names, routes)
		if err != nil {
			return err
		}
		names[s.m.name] = true
		for _, r := range s.routes {
			routes = append(routes, r)
		}
		groups = append(groups, s.groups...)
		all = append(all, s)
	}
	if err := checkCaptures(groups, names); err != nil {
		return err
	}
	for _, s := range all {
		h.mods = append(h.mods, s.m)
		for _, sub := range s.subs {
			h.subs[sub.Event] = append(h.subs[sub.Event], subscriber{m: s.m, sub: sub})
		}
		h.cmds = append(h.cmds, s.cmds...)
		for _, r := range s.routes {
			h.mux.Mount("", r)
			h.routes = append(h.routes, r)
		}
		h.groups = append(h.groups, s.groups...)
	}
	return nil
}

// stage checks mod against names already taken and routes already mounted, and builds what
// Register commits.
func (h *Host) stage(mod core.Module, names map[string]bool, routes []handler.Route) (staged, error) {
	name := mod.Name()
	if err := checkName(name); err != nil {
		return staged{}, err
	}
	if names[name] {
		return staged{}, fmt.Errorf("register %q: name already registered", name)
	}
	m := &module{name: name, mod: mod, log: h.log.With(slog.String("module", name)), timeout: defaultTimeout}
	s := staged{m: m, shards: h.cfg.Shards}
	if err := s.limits(); err != nil {
		return staged{}, fmt.Errorf("register %q: %w", name, err)
	}
	if err := h.stageListener(&s); err != nil {
		return staged{}, fmt.Errorf("register %q: %w", name, err)
	}
	if err := h.stageCommands(&s, routes); err != nil {
		return staged{}, fmt.Errorf("register %q: %w", name, err)
	}
	if err := h.stageComponents(&s); err != nil {
		return staged{}, fmt.Errorf("register %q: %w", name, err)
	}
	if err := stageJobs(&s); err != nil {
		return staged{}, fmt.Errorf("register %q: %w", name, err)
	}
	return s, nil
}

func checkName(name string) error {
	if name == "" {
		return errors.New("register: empty module name")
	}
	if name == chainName || name == routerName {
		return fmt.Errorf("register %q: name is reserved", name)
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return fmt.Errorf("register %q: name must be [a-z0-9-]", name)
		}
	}
	return nil
}

// limits applies the module's core.Limits, if it sets any.
func (s *staged) limits() error {
	l, ok := s.m.mod.(core.Limited)
	if !ok {
		return nil
	}
	lim := l.Limits()
	if lim.Timeout < 0 || lim.Shards < 0 {
		return errors.New("negative timeout or shards")
	}
	if lim.Timeout > 0 {
		s.m.timeout = lim.Timeout
	}
	if lim.Shards > 0 {
		s.shards = lim.Shards
	}
	return nil
}

func (h *Host) stageListener(s *staged) error {
	l, ok := s.m.mod.(core.Listener)
	if !ok {
		return nil
	}
	subs := &core.Subscriptions{}
	l.Listen(subs)
	for _, sub := range subs.List() {
		info, ok := h.events[sub.Event]
		switch {
		case !ok:
			return fmt.Errorf("event %v is not supported by the host", sub.Event)
		case !h.cfg.Intents.Has(info.intent):
			return fmt.Errorf("event %s needs an intent the client doesn't request", info.name)
		case sub.Handle == nil:
			return fmt.Errorf("event %s: nil handler", info.name)
		}
	}
	s.subs = subs.List()
	if len(s.subs) > 0 {
		s.m.shards = newShards(s.shards, h.cfg.MaxQueue, &s.m.c)
	}
	return nil
}

// stageCommands mounts each command in its own group and checks every full path of Create: it
// must reach the handler registered for exactly that path in the group (not a shorter path's,
// which would take it by prefix), and no route mounted before may match it as a command or
// its autocomplete. Patterns match by prefix, so the second check also catches a route
// shadowing another module's command.
func (h *Host) stageCommands(s *staged, routes []handler.Route) error {
	c, ok := s.m.mod.(core.Commander)
	if !ok {
		return nil
	}
	all := c.Commands()
	for i := range all {
		cmd := &all[i]
		if cmd.Mount == nil || cmd.Timeout < 0 {
			return fmt.Errorf("command %q: nil Mount or negative timeout", cmd.Create.Name)
		}
		timeout := cmd.Timeout
		if timeout == 0 {
			timeout = defaultTimeout
		}
		g := handler.New()
		g.Use(h.guard(s.m, timeout))
		var rec []recorded
		if err := mount(func() { cmd.Mount(&recorder{Router: g, routes: &rec}) }); err != nil {
			return fmt.Errorf("command %q: %w", cmd.Create.Name, err)
		}
		for _, p := range commandPaths(cmd.Create) {
			if err := checkPath(p, g, rec, routes); err != nil {
				return err
			}
		}
		routes = append(routes, g)
		s.routes = append(s.routes, g)
		s.groups = append(s.groups, group{owner: s.m.name, r: g, rec: rec})
		s.cmds = append(s.cmds, cmd.Create)
	}
	return nil
}

func checkPath(p string, g *handler.Mux, rec []recorded, routes []handler.Route) error {
	if !g.Match(p, discord.InteractionTypeApplicationCommand, int(discord.ApplicationCommandTypeSlash)) {
		return fmt.Errorf("command path %s has no handler in its Mount", p)
	}
	for _, r := range rec {
		if !r.slash || !matches(r.pattern, p) {
			continue
		}
		if !r.opaque && len(splitPath(r.pattern)) != len(splitPath(p)) {
			return fmt.Errorf("command path %s reaches the handler for %s; register longer paths first", p, r.pattern)
		}
		break
	}
	if earlierMatch(p, routes) {
		return fmt.Errorf("command path %s is already handled by an earlier route", p)
	}
	return nil
}

// earlierMatch reports whether an earlier route would take p's command or its autocomplete.
func earlierMatch(p string, routes []handler.Route) bool {
	for _, r := range routes {
		if r.Match(p, discord.InteractionTypeApplicationCommand, int(discord.ApplicationCommandTypeSlash)) ||
			r.Match(p, discord.InteractionTypeAutocomplete, 0) {
			return true
		}
	}
	return false
}

// componentTypes are the component types a route can be registered for.
func componentTypes() []discord.ComponentType {
	return []discord.ComponentType{
		discord.ComponentTypeButton, discord.ComponentTypeStringSelectMenu, discord.ComponentTypeUserSelectMenu,
		discord.ComponentTypeRoleSelectMenu, discord.ComponentTypeMentionableSelectMenu,
		discord.ComponentTypeChannelSelectMenu,
	}
}

// checkCaptures fails if a command group would take a component or modal under a module's
// "/<name>/": a component, modal or any-type route whose first part is a module's name or a
// variable, or (for what a mounted router hides) one that matches a probe path. Command groups
// come before a module's components in the router, so such a route would run in their place.
func checkCaptures(groups []group, names map[string]bool) error {
	probes := make([]string, 0, 1+len(names))
	probes = append(probes, "/_") // no module can be named "_": only catch-alls match it
	for n := range names {
		probes = append(probes, "/"+n)
	}
	for _, g := range groups {
		for _, r := range g.rec {
			if first := splitPath(r.pattern)[0]; r.component && (isVar(first) || names[first]) {
				return fmt.Errorf("register %q: command route %s takes the component or modal /%s/…",
					g.owner, r.pattern, first)
			}
		}
		for _, base := range probes {
			for _, p := range []string{base, base + "/x"} {
				if takesComponent(g.r, p) {
					return fmt.Errorf("register %q: a command route takes the component or modal %s",
						g.owner, p)
				}
			}
		}
	}
	return nil
}

func takesComponent(r handler.Route, p string) bool {
	if r.Match(p, discord.InteractionTypeModalSubmit, 0) {
		return true
	}
	for _, t := range componentTypes() {
		if r.Match(p, discord.InteractionTypeComponent, int(t)) {
			return true
		}
	}
	return false
}

// recorded is one route a command's Mount registered.
type recorded struct {
	pattern   string // full pattern, with the prefixes of enclosing Routes
	slash     bool   // can take a slash command
	component bool   // can take a component or modal
	opaque    bool   // a mounted router: what it matches isn't known
}

// recorder wraps the router handed to a Mount and records, in order, every route it
// registers, so the host can tell which handler each command path reaches and whether a route
// would take components. The router matches routes in registration order, depth first, which
// is the order recorded.
type recorder struct {
	handler.Router
	prefix string
	routes *[]recorded
}

func (r *recorder) note(pattern string, slash, component bool) {
	*r.routes = append(*r.routes, recorded{pattern: r.prefix + pattern, slash: slash, component: component})
}

func (r *recorder) child(sub handler.Router, prefix string) *recorder {
	return &recorder{Router: sub, prefix: r.prefix + prefix, routes: r.routes}
}

// Interaction records the pattern and registers h.
func (r *recorder) Interaction(pattern string, h handler.InteractionHandler) {
	r.note(pattern, true, true)
	r.Router.Interaction(pattern, h)
}

// Command records the pattern and registers h.
func (r *recorder) Command(pattern string, h handler.CommandHandler) {
	r.note(pattern, true, false)
	r.Router.Command(pattern, h)
}

// SlashCommand records the pattern and registers h.
func (r *recorder) SlashCommand(pattern string, h handler.SlashCommandHandler) {
	r.note(pattern, true, false)
	r.Router.SlashCommand(pattern, h)
}

// Component records the pattern and registers h.
func (r *recorder) Component(pattern string, h handler.ComponentHandler) {
	r.note(pattern, false, true)
	r.Router.Component(pattern, h)
}

// ButtonComponent records the pattern and registers h.
func (r *recorder) ButtonComponent(pattern string, h handler.ButtonComponentHandler) {
	r.note(pattern, false, true)
	r.Router.ButtonComponent(pattern, h)
}

// SelectMenuComponent records the pattern and registers h.
func (r *recorder) SelectMenuComponent(pattern string, h handler.SelectMenuComponentHandler) {
	r.note(pattern, false, true)
	r.Router.SelectMenuComponent(pattern, h)
}

// Modal records the pattern and registers h.
func (r *recorder) Modal(pattern string, h handler.ModalHandler) {
	r.note(pattern, false, true)
	r.Router.Modal(pattern, h)
}

// Route records the routes registered inside fn under pattern.
func (r *recorder) Route(pattern string, fn func(r handler.Router)) handler.Router {
	return r.Router.Route(pattern, func(sub handler.Router) { fn(r.child(sub, pattern)) })
}

// Group records the routes registered inside fn.
func (r *recorder) Group(fn func(r handler.Router)) {
	r.Router.Group(func(sub handler.Router) { fn(r.child(sub, "")) })
}

// Mount records an opaque route and mounts router.
func (r *recorder) Mount(pattern string, router handler.Router) {
	*r.routes = append(*r.routes, recorded{pattern: r.prefix + pattern, slash: true, opaque: true})
	r.Router.Mount(pattern, router)
}

// matches reports whether path matches pattern the way handler.Mux does: by prefix, part by
// part, with "{var}" parts matching anything.
func matches(pattern, path string) bool {
	pp, parts := splitPath(pattern), splitPath(path)
	if len(parts) < len(pp) {
		return false
	}
	for i, x := range pp {
		if !isVar(x) && x != parts[i] {
			return false
		}
	}
	return true
}

func isVar(part string) bool {
	return strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}")
}

func splitPath(p string) []string {
	return strings.Split(strings.TrimPrefix(p, "/"), "/")
}

// stageComponents mounts the module's components under "/<name>" with its timeout.
func (h *Host) stageComponents(s *staged) error {
	in, ok := s.m.mod.(core.Interactive)
	if !ok {
		return nil
	}
	g := handler.New()
	err := mount(func() {
		g.Route("/"+s.m.name, func(r handler.Router) {
			r.Use(h.guard(s.m, s.m.timeout))
			in.Components(r)
		})
	})
	if err != nil {
		return fmt.Errorf("components: %w", err)
	}
	s.routes = append(s.routes, g)
	return nil
}

// mount runs a module's Mount or Components, turning disgo's panics on a bad pattern into an
// error.
func mount(fn func()) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("mount panicked: %v", p)
		}
	}()
	fn()
	return nil
}

func stageJobs(s *staged) error {
	w, ok := s.m.mod.(core.Worker)
	if !ok {
		return nil
	}
	seen := make(map[string]bool)
	for _, j := range w.Jobs() {
		if j.Name == "" || j.Run == nil || seen[j.Name] {
			return fmt.Errorf("job %q: empty or repeated name, or nil Run", j.Name)
		}
		seen[j.Name] = true
		s.m.jobs = append(s.m.jobs, j)
	}
	return nil
}

// commandPaths lists the full paths of c as the router sees them: "/name", or one per
// subcommand ("/name/sub", "/name/group/sub").
func commandPaths(c discord.SlashCommandCreate) []string {
	base := "/" + c.Name
	var out []string
	for _, o := range c.Options {
		switch o := o.(type) {
		case discord.ApplicationCommandOptionSubCommand:
			out = append(out, base+"/"+o.Name)
		case discord.ApplicationCommandOptionSubCommandGroup:
			for _, sub := range o.Options {
				out = append(out, base+"/"+o.Name+"/"+sub.Name)
			}
		default: // a plain option: the command itself is the path
		}
	}
	if len(out) == 0 {
		out = []string{base}
	}
	return out
}

// Chain sets the message chain: steps run in order for each guild message, sharded by author.
// It fails unless every step is a registered module, none repeats, every registered Trigger
// is a step, and the client receives guild messages. Call it once, after Register and before
// Start.
func (h *Host) Chain(steps ...core.Trigger) error {
	if h.started || h.chain != nil {
		return errors.New("chain: call once, before Start")
	}
	if len(steps) > 0 && !h.cfg.Intents.Has(gateway.IntentGuildMessages) {
		return errors.New("chain: needs the guild messages intent")
	}
	c := &chain{log: h.log.With(slog.String("module", chainName))}
	in := make(map[*module]bool)
	for _, t := range steps {
		m := h.moduleOf(t)
		if m == nil {
			return fmt.Errorf("chain: step %T is not a registered module", t)
		}
		if in[m] {
			return fmt.Errorf("chain: %q appears twice", m.name)
		}
		in[m] = true
		c.steps = append(c.steps, step{m: m, t: t})
	}
	for _, m := range h.mods {
		if _, ok := m.mod.(core.Trigger); ok && !in[m] {
			return fmt.Errorf("chain: trigger %q is not in the chain", m.name)
		}
	}
	c.shards = newShards(h.cfg.Shards, h.cfg.MaxQueue, &c.c)
	h.chain = c
	return nil
}

// moduleOf finds the registered module that is t. A comparable type holding an uncomparable
// value makes == panic; such a step matches nothing.
func (h *Host) moduleOf(t core.Trigger) (found *module) {
	defer func() {
		if recover() != nil {
			found = nil
		}
	}()
	tt := reflect.TypeOf(t)
	if tt == nil || !tt.Comparable() {
		return nil
	}
	for _, m := range h.mods {
		if reflect.TypeOf(m.mod) == tt && any(m.mod) == any(t) {
			return m
		}
	}
	return nil
}
