package main

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"path/filepath"
	"slices"
	"strings"
)

// Resolve only explicitly named Go functions. A task naming two functions,
// two tasks naming one function or two possible definitions stay exploratory.
type draftCalls struct {
	tests   map[string]bool
	tip     string
	tasks   map[string][]int
	matches [][]callTarget
}
type callTarget struct {
	file, part string
	offset     int
}

func newDraftCalls(tasks []string) *draftCalls {
	c := &draftCalls{tasks: map[string][]int{}, matches: make([][]callTarget, len(tasks))}
	for i, task := range tasks {
		for _, word := range strings.Fields(task) {
			name := strings.Trim(word, "`'\".,;:")
			if !strings.HasSuffix(name, "()") && !strings.Contains(name, ".go#") {
				continue
			}
			name = strings.TrimPrefix(strings.TrimSuffix(name, "()"), "./")
			if !slices.Contains(c.tasks[name], i) {
				c.tasks[name] = append(c.tasks[name], i)
			}
		}
	}
	return c
}

// Match build tags on the committed file, even in a dirty checkout.
func activeGoFile(path, body string) bool {
	ctx := build.Default
	ctx.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(body)), nil }
	ok, _ := ctx.MatchFile(filepath.Dir(path), filepath.Base(path))
	return ok
}

func draftTest(fn *ast.FuncDecl) bool {
	if fn.Recv != nil || fn.Type.Results != nil || fn.Type.Params.NumFields() != 1 || !jsre(`^Test($|[^\p{Ll}])`).MatchString(fn.Name.Name) {
		return false
	}
	ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := ptr.X.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "T"
}

func (c *draftCalls) index(path, body string) {
	if len(c.tasks) == 0 || strings.ContainsAny(path, "#\r\n") || strings.HasPrefix(path, "--") {
		return
	}
	if c.tests != nil {
		if strings.Contains("/"+path, "/vendor/") || strings.Contains("/"+path, "/testdata/") || !activeGoFile(path, body) {
			return
		}
		if strings.HasSuffix(path, "_test.go") {
			c.tests[path] = true
		}
	}
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, path, body, parser.SkipObjectResolution)
	if err != nil {
		return
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Name.Name == "init" {
			continue
		}
		name := fn.Name.Name
		if fn.Recv != nil {
			if len(fn.Recv.List) != 1 {
				continue
			}
			recv, ok := callName(fn.Recv.List[0].Type).(*ast.Ident)
			if !ok {
				continue
			}
			name = recv.Name + "." + name
		}
		target := callTarget{path, name, fs.PositionFor(fn.Name.Pos(), false).Offset}
		for _, key := range []string{name, path + "#" + name} {
			for _, i := range c.tasks[key] {
				if !slices.Contains(c.matches[i], target) {
					c.matches[i] = append(c.matches[i], target)
				}
			}
		}
	}
}

func callName(e ast.Expr) ast.Expr {
	for {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.IndexListExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		default:
			return e
		}
	}
}

func (c *draftCalls) order(queue [][]string) {
	type location struct {
		path   string
		offset int
	}
	owners := map[location]int{}
	dirs := map[string]bool{}
	for i, m := range c.matches {
		if len(m) != 1 {
			continue
		}
		key := location{m[0].file, m[0].offset}
		if _, ok := owners[key]; ok {
			owners[key] = -1
		} else {
			owners[key] = i
		}
		dirs[filepath.Dir(key.path)] = true
	}
	if len(dirs) == 0 {
		return
	}
	for path := range c.tests {
		dirs[filepath.Dir(path)] = true
	}
	src := loadGoSnapshot(c.tip, dirs)
	if c.tests != nil {
		src.include = activeGoFile
	}
	tests := map[location]string{}
	place := func(pos token.Pos) location {
		p := src.fs.PositionFor(pos, false)
		return location{p.Filename, p.Offset}
	}
	// Keep the full call graph, including local imports with no scheduled
	// edits. Different package checks can parse the same file twice.
	calls := map[location][]location{}
	// Keep the receiver with its caller. Joining all implementations at a
	// shared helper would make every client wait for every other client.
	type parameter struct {
		fn    location
		index int
	}
	type invocation struct {
		slot   parameter
		method *types.Func
	}
	type argument struct {
		source   parameter
		concrete types.Type
	}
	inputs := map[parameter][]argument{}
	var pending []invocation
	resolve := func(a argument, method *types.Func) {
		if a.source.index >= 0 {
			pending = append(pending, invocation{a.source, method})
		} else {
			obj, _, _ := types.LookupFieldOrMethod(a.concrete, false, method.Pkg(), method.Name())
			if impl, ok := obj.(*types.Func); ok {
				from := a.source.fn
				calls[from] = append(calls[from], place(impl.Origin().Pos()))
			}
		}
	}
	for dir := range dirs {
		info := types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}}
		files, pkg := goTestSources(&src, dir, &info, map[string]bool{"": true})
		for _, file := range files {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				from := place(fn.Name.Pos())
				if c.tests[from.path] && pkg != "." && !strings.HasPrefix(pkg, "/") && draftTest(fn) {
					tests[from] = pkg + "/" + fn.Name.Name
				}
				if _, seen := calls[from]; seen {
					continue
				}
				calls[from] = nil
				visitStaticCalls(fn, &info, func(f *types.Func) {
					calls[from] = append(calls[from], place(f.Origin().Pos()))
				}, func(f *types.Func, index, source int, t types.Type) {
					a := argument{parameter{from, source}, t}
					if index < 0 {
						resolve(a, f)
						return
					}
					key := parameter{place(f.Origin().Pos()), index}
					inputs[key] = append(inputs[key], a)
				})
			}
		}
	}
	seenCalls := map[invocation]bool{}
	for len(pending) > 0 {
		use := pending[0]
		pending = pending[1:]
		if seenCalls[use] {
			continue
		}
		seenCalls[use] = true
		for _, a := range inputs[use.slot] {
			resolve(a, use.method)
		}
	}
	// Stop at the next assigned function. That task takes care of its
	// own prerequisites, even if several paths lead to the same helper.
	nearest := func(root location) []int {
		var found []int
		seen := map[location]bool{root: true}
		stack := []location{root}
		for len(stack) > 0 {
			k := len(stack) - 1
			at := stack[k]
			stack = stack[:k]
			for _, to := range calls[at] {
				if seen[to] {
					continue
				}
				seen[to] = true
				if j, ok := owners[to]; ok && j >= 0 {
					found = append(found, j)
				} else {
					stack = append(stack, to)
				}
			}
		}
		return found
	}
	edges := make([][]int, len(queue))
	for root, i := range owners {
		if i >= 0 {
			edges[i] = nearest(root)
		}
	}
	required := make([][]string, len(queue))
	for root, name := range tests {
		if i, ok := owners[root]; ok && i >= 0 {
			required[i] = append(required[i], name)
			continue
		}
		for _, i := range nearest(root) {
			required[i] = append(required[i], name)
		}
	}
	// Tasks in a call cycle can start together. A caller outside the
	// cycle needs every member, even when it calls only one directly.
	groups := callGroups(edges)
	for _, i := range owners {
		if i < 0 {
			continue
		}
		m := c.matches[i][0]
		args := queue[i]
		args[1] = m.file + "#" + m.part
		args = args[:4]
		var deps []int
		for _, j := range edges[i] {
			if groups[i][0] != groups[j][0] {
				deps = append(deps, groups[j]...)
			}
		}
		slices.Sort(deps)
		for _, j := range slices.Compact(deps) {
			args = append(args, "--after", queue[j][3])
		}
		slices.Sort(required[i])
		for _, name := range slices.Compact(required[i]) {
			args = append(args, "--passes", name)
		}
		queue[i] = args
	}
}

// A closure declaration alone does not call its body. Follow directly
// invoked literals and local functions with one unambiguous binding.
func visitStaticCalls(fn *ast.FuncDecl, info *types.Info, visit func(*types.Func), pass func(*types.Func, int, int, types.Type)) {
	body := fn.Body
	params := map[types.Object]int{}
	if obj, ok := info.Defs[fn.Name].(*types.Func); ok {
		args := obj.Type().(*types.Signature).Params()
		for i := 0; i < args.Len(); i++ {
			params[args.At(i)] = i
		}
	}
	origins := map[types.Object]ast.Expr{}
	invalidate := func(e ast.Expr) {
		if id, ok := e.(*ast.Ident); ok {
			obj := info.ObjectOf(id)
			delete(params, obj)
			delete(origins, obj)
		}
	}

	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ValueSpec:
			if len(x.Names) == len(x.Values) {
				for i, id := range x.Names {
					if obj := info.Defs[id]; obj != nil {
						origins[obj] = ast.Unparen(x.Values[i])
					}
				}
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				invalidate(ast.Unparen(x.X))
			}
		case *ast.RangeStmt:
			invalidate(x.Key)
			invalidate(x.Value)
		}
		a, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for i, lhs := range a.Lhs {
			invalidate(ast.Unparen(lhs))
			if id, ok := lhs.(*ast.Ident); ok && info.Defs[id] != nil && a.Tok == token.DEFINE && len(a.Lhs) == len(a.Rhs) {
				origins[info.Defs[id]] = ast.Unparen(a.Rhs[i])
			}
		}
		return true
	})
	// Negative index denotes a method receiver. Negative source denotes
	// a known value rather than a parameter forwarded by this function.
	send := func(f *types.Func, index int, e ast.Expr) {
		// An interface may be forwarded through local aliases. Bound
		// the walk even on a snapshot with invalid cyclic definitions.
		for depth := 0; depth <= len(origins); depth++ {
			if t := info.TypeOf(e); t != nil && !types.IsInterface(t) {
				pass(f, index, -1, t)
				return
			}
			id, ok := ast.Unparen(e).(*ast.Ident)
			if !ok {
				return
			}
			obj := info.Uses[id]
			if i, ok := params[obj]; ok {
				pass(f, index, i, nil)
				return
			}
			e = origins[obj]
			if e == nil {
				return
			}
		}
	}
	seen := map[*ast.FuncLit]bool{}
	var walk func(ast.Node) bool
	walk = func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		expr := callName(call.Fun)
		sel, _ := expr.(*ast.SelectorExpr)
		if sel != nil {
			expr = sel.Sel
		}
		lit, _ := expr.(*ast.FuncLit)
		if id, ok := expr.(*ast.Ident); ok {
			obj := info.Uses[id]
			if f, ok := obj.(*types.Func); ok {
				sig := f.Type().(*types.Signature)
				args := call.Args
				var recv ast.Expr
				if sel != nil {
					recv = sel.X
					if selection := info.Selections[sel]; selection != nil && selection.Kind() == types.MethodExpr && len(args) > 0 {
						recv, args = args[0], args[1:]
					}
				}
				if sig.Recv() != nil && types.IsInterface(sig.Recv().Type()) && recv != nil {
					send(f, -1, recv)
				} else {
					visit(f)
					if len(args) == sig.Params().Len() {
						for i, arg := range args {
							if types.IsInterface(sig.Params().At(i).Type()) {
								send(f, i, arg)
							}
						}
					}
				}
			}
			lit, _ = origins[obj].(*ast.FuncLit)
		}
		if lit != nil && !seen[lit] {
			seen[lit] = true
			ast.Inspect(lit.Body, walk)
		}
		return true
	}
	ast.Inspect(body, walk)
}

// Kosaraju's algorithm visits callers in reverse finish order.
// Every member shares the same slice, with its group leader first.
func callGroups(edges [][]int) [][]int {
	back := make([][]int, len(edges))
	seen := make([]bool, len(edges))
	var order []int
	var visit func(int)
	visit = func(i int) {
		if seen[i] {
			return
		}
		seen[i] = true
		for _, j := range edges[i] {
			back[j] = append(back[j], i)
			visit(j)
		}
		order = append(order, i)
	}
	for i := range edges {
		visit(i)
	}
	slices.Reverse(order)
	groups := make([][]int, len(edges))
	for _, i := range order {
		if !seen[i] {
			continue
		}
		seen[i] = false
		group := []int{i}
		for k := 0; k < len(group); k++ {
			for _, j := range back[group[k]] {
				if seen[j] {
					seen[j] = false
					group = append(group, j)
				}
			}
		}
		for _, j := range group {
			groups[j] = group
		}
	}
	return groups
}
