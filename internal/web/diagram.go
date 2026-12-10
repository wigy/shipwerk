package web

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/wigy/shipwerk/internal/store"
)

// Diagram is a laid-out module diagram rendered as SVG by planning.html.
//
// Layout is layered (Sugiyama style): a module sits below the modules that
// point at it, so dependencies flow downward. Edges spanning several layers
// get invisible waypoints in the layers in between, so they run through the
// gaps between boxes instead of across them.
type Diagram struct {
	Width, Height float64
	Boxes         []Box
	Edges         []Edge
}

type Box struct {
	Key, Title string
	Status     string
	X, Y, W, H float64
	Lines      []string // wrapped summary
}

type Edge struct {
	Path         string
	Kind         string
	Label        string
	LabelX       float64
	LabelY       float64
	From, To     string
	MarkerStart  string
	MarkerEnd    string
	Dashed       bool
	LabelVisible bool
}

const (
	boxW      = 230.0
	dummyW    = 14.0
	titleH    = 30.0
	lineH     = 16.0
	padY      = 10.0
	gapX      = 40.0
	gapY      = 90.0
	margin    = 30.0
	charsLine = 32
	maxLines  = 4
	labelH    = 14.0
)

type pt struct{ X, Y float64 }

// lnode is a module (real) or a waypoint of a long edge (dummy).
type lnode struct {
	real  int // module index, or -1 for a dummy
	layer int
	w, h  float64
	x, y  float64 // top-left
	up    []int   // neighbours in the layer above
	down  []int   // neighbours in the layer below
}

// route is one relation as a chain of layout nodes from the upper end to the
// lower end; reversed means the relation points upward.
type route struct {
	rel      store.Relation
	chain    []int
	reversed bool
	same     bool // both ends in one layer
}

func layoutDiagram(mods []store.Module, rels []store.Relation) Diagram {
	if len(mods) == 0 {
		return Diagram{}
	}
	idx := map[string]int{}
	for i, m := range mods {
		idx[m.Key] = i
	}
	type pair struct{ f, t int }
	var pairs []pair
	var valid []store.Relation
	out := make([][]int, len(mods))
	in := make([][]int, len(mods))
	for _, r := range rels {
		f, ok1 := idx[r.From]
		t, ok2 := idx[r.To]
		if !ok1 || !ok2 || f == t {
			continue
		}
		pairs = append(pairs, pair{f, t})
		valid = append(valid, r)
		out[f] = append(out[f], t)
		in[t] = append(in[t], f)
	}

	// Layers: longest path in topological order; edges pointing backwards in
	// that order (cycles) don't push layers down.
	order := topo(len(mods), out, in)
	pos := make([]int, len(mods))
	for i, n := range order {
		pos[n] = i
	}
	layer := make([]int, len(mods))
	for _, n := range order {
		for _, t := range out[n] {
			if pos[t] > pos[n] && layer[t] < layer[n]+1 {
				layer[t] = layer[n] + 1
			}
		}
	}

	nodes := make([]lnode, len(mods))
	for i, m := range mods {
		lines := wrap(m.Summary, charsLine, maxLines)
		nodes[i] = lnode{real: i, layer: layer[i], w: boxW,
			h: titleH + padY*2 + float64(max(len(lines), 1))*lineH}
	}
	link := func(a, b int) { // a is one layer above b
		nodes[a].down = append(nodes[a].down, b)
		nodes[b].up = append(nodes[b].up, a)
	}
	routes := make([]route, len(pairs))
	for i, p := range pairs {
		top, bottom, rev := p.f, p.t, false
		if layer[top] > layer[bottom] {
			top, bottom, rev = bottom, top, true
		}
		r := route{rel: valid[i], reversed: rev, chain: []int{top}}
		if layer[top] == layer[bottom] {
			r.same = true
			r.chain = append(r.chain, bottom)
			routes[i] = r
			continue
		}
		prev := top
		for l := layer[top] + 1; l < layer[bottom]; l++ {
			nodes = append(nodes, lnode{real: -1, layer: l, w: dummyW})
			d := len(nodes) - 1
			link(prev, d)
			r.chain = append(r.chain, d)
			prev = d
		}
		link(prev, bottom)
		r.chain = append(r.chain, bottom)
		routes[i] = r
	}

	nLayers := 0
	for _, n := range nodes {
		nLayers = max(nLayers, n.layer+1)
	}
	rows := make([][]int, nLayers)
	for _, n := range order { // real nodes in topological order first
		rows[layer[n]] = append(rows[layer[n]], n)
	}
	for i := len(mods); i < len(nodes); i++ {
		rows[nodes[i].layer] = append(rows[nodes[i].layer], i)
	}

	// Ordering within layers: barycenter sweeps down and up.
	rank := make([]float64, len(nodes))
	setRank := func() {
		for _, row := range rows {
			for i, n := range row {
				rank[n] = float64(i) - float64(len(row)-1)/2
			}
		}
	}
	setRank()
	bary := func(n int, nb []int) float64 {
		if len(nb) == 0 {
			return rank[n]
		}
		s := 0.0
		for _, x := range nb {
			s += rank[x]
		}
		return s / float64(len(nb))
	}
	for sweep := 0; sweep < 8; sweep++ {
		for k := range rows {
			l, down := k, sweep%2 == 0
			if !down {
				l = len(rows) - 1 - k
			}
			row := rows[l]
			sort.SliceStable(row, func(i, j int) bool {
				a, b := nodes[row[i]].up, nodes[row[j]].up
				if !down {
					a, b = nodes[row[i]].down, nodes[row[j]].down
				}
				return bary(row[i], a) < bary(row[j], b)
			})
			setRank()
		}
	}

	// Geometry: rows stacked, each centered.
	rowW := func(row []int) float64 {
		w := 0.0
		for i, n := range row {
			if i > 0 {
				w += gapX
			}
			w += nodes[n].w
		}
		return w
	}
	width := 0.0
	for _, row := range rows {
		width = math.Max(width, rowW(row))
	}
	d := Diagram{Width: width + 2*margin}
	rowTop := make([]float64, nLayers)
	rowH := make([]float64, nLayers)
	y := margin
	for l, row := range rows {
		for _, n := range row {
			rowH[l] = math.Max(rowH[l], nodes[n].h)
		}
		rowTop[l] = y
		x := margin + (width-rowW(row))/2
		for _, n := range row {
			nodes[n].x, nodes[n].y = x, y
			x += nodes[n].w + gapX
		}
		y += rowH[l] + gapY
	}
	for i := len(mods); i < len(nodes); i++ {
		nodes[i].h = rowH[nodes[i].layer]
	}
	d.Height = y - gapY + margin

	d.Boxes = make([]Box, len(mods))
	for i, m := range mods {
		n := nodes[i]
		d.Boxes[i] = Box{Key: m.Key, Title: m.Title, Status: m.Status, X: n.x, Y: n.y, W: n.w, H: n.h,
			Lines: wrap(m.Summary, charsLine, maxLines)}
	}

	// Ports: spread each box's connections along its top and bottom edges,
	// ordered by where the other end lies, to avoid crossings at the box.
	type portKey struct {
		route  int
		bottom bool
	}
	ports := map[portKey]float64{}
	spread := func(n int, bottom bool, items []int, other func(int) float64) {
		sort.SliceStable(items, func(i, j int) bool { return other(items[i]) < other(items[j]) })
		span := nodes[n].w * 0.7
		for k, r := range items {
			x := nodes[n].x + nodes[n].w/2
			if len(items) > 1 {
				x = nodes[n].x + (nodes[n].w-span)/2 + span*float64(k)/float64(len(items)-1)
			}
			ports[portKey{r, bottom}] = x
		}
	}
	center := func(n int) float64 { return nodes[n].x + nodes[n].w/2 }
	for i := range mods {
		var downs, ups []int
		for ri, r := range routes {
			if r.same {
				continue
			}
			if r.chain[0] == i {
				downs = append(downs, ri)
			}
			if r.chain[len(r.chain)-1] == i {
				ups = append(ups, ri)
			}
		}
		spread(i, true, downs, func(ri int) float64 { return center(routes[ri].chain[1]) })
		spread(i, false, ups, func(ri int) float64 { return center(routes[ri].chain[len(routes[ri].chain)-2]) })
	}

	var labels []pt
	for ri, r := range routes {
		var pts []pt
		var path string
		if r.same {
			a, b := nodes[r.chain[0]], nodes[r.chain[1]]
			if r.reversed {
				a, b = b, a
			}
			var x1, x2 float64
			if b.x > a.x {
				x1, x2 = a.x+a.w, b.x
			} else {
				x1, x2 = a.x, b.x+b.w
			}
			y1, y2 := a.y+titleH/2, b.y+titleH/2
			lift := math.Min(60, math.Abs(x2-x1)/3+20)
			path = fmt.Sprintf("M%.1f %.1f C%.1f %.1f %.1f %.1f %.1f %.1f", x1, y1, x1, y1-lift, x2, y2-lift, x2, y2)
			pts = []pt{{x1, y1 - lift*0.75}, {x2, y2 - lift*0.75}}
		} else {
			first, last := r.chain[0], r.chain[len(r.chain)-1]
			pts = append(pts, pt{ports[portKey{ri, true}], nodes[first].y + nodes[first].h})
			for _, n := range r.chain[1 : len(r.chain)-1] {
				cx := center(n)
				pts = append(pts, pt{cx, nodes[n].y}, pt{cx, nodes[n].y + nodes[n].h})
			}
			pts = append(pts, pt{ports[portKey{ri, false}], nodes[last].y})
			if r.reversed {
				for i, j := 0, len(pts)-1; i < j; i, j = i+1, j-1 {
					pts[i], pts[j] = pts[j], pts[i]
				}
			}
			path = smooth(pts)
		}
		e := Edge{Path: path, Kind: r.rel.Kind, Label: r.rel.Label, From: r.rel.From, To: r.rel.To,
			LabelVisible: r.rel.Label != ""}
		if e.LabelVisible {
			// Label on the first segment leaving the source, nudged clear of
			// labels already placed.
			a, b := pts[0], pts[1]
			lp := pt{(a.X + b.X) / 2, (a.Y+b.Y)/2 + 4}
			w := float64(len([]rune(e.Label)))*6.5 + 6
			for tries := 0; tries < 8 && collides(lp, w, labels); tries++ {
				lp.Y += labelH + 2
			}
			labels = append(labels, pt{lp.X, lp.Y}, pt{w, 0})
			e.LabelX, e.LabelY = lp.X, lp.Y
		}
		switch r.rel.Kind { // UML notation
		case "depends_on":
			e.Dashed, e.MarkerEnd = true, "url(#arrow-open)"
		case "contains":
			e.MarkerStart = "url(#diamond)"
		case "extends":
			e.MarkerEnd = "url(#triangle)"
		default: // uses
			e.MarkerEnd = "url(#arrow-open)"
		}
		d.Edges = append(d.Edges, e)
	}
	return d
}

// smooth draws a path through vertical-ish points with vertical tangents.
func smooth(p []pt) string {
	var b strings.Builder
	fmt.Fprintf(&b, "M%.1f %.1f", p[0].X, p[0].Y)
	for i := 1; i < len(p); i++ {
		a, c := p[i-1], p[i]
		if a.X == c.X {
			fmt.Fprintf(&b, " L%.1f %.1f", c.X, c.Y)
			continue
		}
		my := (a.Y + c.Y) / 2
		fmt.Fprintf(&b, " C%.1f %.1f %.1f %.1f %.1f %.1f", a.X, my, c.X, my, c.X, c.Y)
	}
	return b.String()
}

// collides reports whether a label centered at p with width w overlaps any
// placed label; placed holds (center, (width, 0)) pairs.
func collides(p pt, w float64, placed []pt) bool {
	for i := 0; i+1 < len(placed); i += 2 {
		q, qw := placed[i], placed[i+1].X
		if math.Abs(p.X-q.X) < (w+qw)/2 && math.Abs(p.Y-q.Y) < labelH {
			return true
		}
	}
	return false
}

// topo returns nodes roots-first (Kahn), breaking cycles at the earliest
// remaining node in the original order.
func topo(n int, out, in [][]int) []int {
	deg := make([]int, n)
	for i := range in {
		deg[i] = len(in[i])
	}
	var q, order []int
	for i := 0; i < n; i++ {
		if deg[i] == 0 {
			q = append(q, i)
		}
	}
	done := make([]bool, n)
	for len(order) < n {
		if len(q) == 0 {
			for i := 0; i < n; i++ {
				if !done[i] {
					q = append(q, i)
					break
				}
			}
		}
		x := q[0]
		q = q[1:]
		if done[x] {
			continue
		}
		done[x] = true
		order = append(order, x)
		for _, t := range out[x] {
			deg[t]--
			if deg[t] == 0 && !done[t] {
				q = append(q, t)
			}
		}
	}
	return order
}

// wrap breaks s into at most maxLines lines of about width characters.
func wrap(s string, width, maxLines int) []string {
	var lines []string
	cur := ""
	for _, w := range strings.Fields(s) {
		switch {
		case cur == "":
			cur = w
		case len([]rune(cur))+1+len([]rune(w)) <= width:
			cur += " " + w
		default:
			lines = append(lines, cur)
			cur = w
		}
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	if len(lines) > maxLines {
		lines = lines[:maxLines]
		last := []rune(lines[maxLines-1])
		if len(last) > width-1 {
			last = last[:width-1]
		}
		lines[maxLines-1] = string(last) + "…"
	}
	return lines
}
