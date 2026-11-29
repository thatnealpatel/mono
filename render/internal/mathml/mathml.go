package mathml

import (
	"bytes"
	"html"
	"strconv"
	"strings"

	"patel.codes/render/internal/latex"
)

func Render(expr string, display bool) (string, error) {
	nodes, err := latex.Parse(expr)
	if err != nil {
		return "", err
	}
	w := writer{style: textStyle}
	if display {
		w.style = displayStyle
		w.raw(`<math display="block">`)
	} else {
		w.raw(`<math>`)
	}
	w.nodes(nodes)
	w.raw(`</math>`)
	return w.String(), nil
}

type writer struct {
	bytes.Buffer
	style mathStyle
	// upright is set inside \rm.
	upright bool
}

type mathStyle uint8

const (
	displayStyle mathStyle = iota
	textStyle
	scriptStyle
	scriptScriptStyle
)

func (w *writer) raw(s string)  { w.WriteString(s) }
func (w *writer) text(s string) { w.WriteString(html.EscapeString(s)) }

func (w *writer) nodes(nodes []latex.Node) {
	w.nodesAfter(nodes, atomNone)
}

// nodesAfter can supply the virtual ordinary atom at an aligned RHS.
// It affects spacing, not the tree.
func (w *writer) nodesAfter(nodes []latex.Node, initial atomClass) {
	if len(nodes) == 0 {
		w.raw("<mrow></mrow>")
		return
	}
	if len(nodes) > 1 {
		w.raw("<mrow>")
	}
	classes := normalizedAtomClasses(nodes, initial)
	first := true
	for i, node := range nodes {
		leading := first && initial == atomOrd && !isMathSpace(node)
		if !isMathSpace(node) {
			first = false
		}
		if limitOperatorBase(node) {
			left, right := limitOperatorSpaces(classes, i, initial)
			if left != "0em" {
				w.raw(`<mspace width="` + left + `"/>`)
			}
			w.node(node)
			if right != "0em" {
				w.raw(`<mspace width="` + right + `"/>`)
			}
			continue
		}
		if leading && classifyAtom(node) == atomRelation {
			w.relationNode(node, "0.2778em", relationSpace(nodes, i, 1))
			continue
		}
		if leading && classifyAtom(node) == atomBinary {
			left, right := binarySpaces(classes, i)
			w.binaryNode(node, left, right)
			continue
		}
		if _, ok := relationBase(node); ok {
			w.relationNode(node, relationSpace(nodes, i, -1), relationSpace(nodes, i, 1))
			continue
		}
		if binaryBase(node) {
			leftSpace, rightSpace := binarySpaces(classes, i)
			w.binaryNode(node, leftSpace, rightSpace)
			continue
		}
		w.node(node)
	}
	if len(nodes) > 1 {
		w.raw("</mrow>")
	}
}

func (w *writer) node(node latex.Node) {
	switch node := node.(type) {
	case latex.List:
		w.nodes(node)
	case latex.Letter:
		if w.upright {
			w.raw(`<mi mathvariant="normal">`)
			w.text(string(node))
			w.raw("</mi>")
		} else {
			w.element("mi", string(node))
		}
	case latex.Number:
		w.element("mn", string(node))
	case latex.Operator:
		w.operator(string(node))
	case latex.Sup:
		if limitOperatorBase(node.Base) {
			w.raw(`<mover accent="false">`)
			w.node(node.Base)
			w.script(node.Script)
			w.raw(`</mover>`)
			return
		}
		if command, ok := braceBase(node.Base); ok {
			w.raw("<mover>")
			w.brace(command)
			w.script(node.Script)
			w.raw("</mover>")
			return
		}
		w.raw("<msup>")
		w.node(node.Base)
		w.script(node.Script)
		w.raw("</msup>")
	case latex.Sub:
		if limitOperatorBase(node.Base) {
			w.raw(`<munder accentunder="false">`)
			w.node(node.Base)
			w.script(node.Script)
			w.raw(`</munder>`)
			return
		}
		if command, ok := braceBase(node.Base); ok {
			w.raw("<munder>")
			w.brace(command)
			w.script(node.Script)
			w.raw("</munder>")
			return
		}
		w.raw("<msub>")
		w.node(node.Base)
		w.script(node.Script)
		w.raw("</msub>")
	case latex.SubSup:
		if limitOperatorBase(node.Base) {
			w.raw(`<munderover accent="false" accentunder="false">`)
			w.node(node.Base)
			w.script(node.Sub)
			w.script(node.Sup)
			w.raw(`</munderover>`)
			return
		}
		if command, ok := braceBase(node.Base); ok {
			w.raw("<munderover>")
			w.brace(command)
			w.script(node.Sub)
			w.script(node.Sup)
			w.raw("</munderover>")
			return
		}
		w.raw("<msubsup>")
		w.node(node.Base)
		w.script(node.Sub)
		w.script(node.Sup)
		w.raw("</msubsup>")
	case latex.Space:
		w.raw(`<mspace width="0.25em"/>`)
	case latex.Delimited:
		w.raw("<mrow>")
		w.delimiter(node.Open)
		w.nodes(node.Body)
		w.delimiter(node.Close)
		w.raw("</mrow>")
	case latex.Env:
		w.environment(node)
	case latex.Command:
		w.command(node)
	}
}

func (w *writer) script(node latex.Node) {
	previous := w.style
	w.style = min(w.style+2, scriptScriptStyle)
	defer w.restoreStyle(previous)
	w.node(node)
}

func (w *writer) styleArguments(style mathStyle, args [][]latex.Node) {
	previous := w.style
	w.style = style
	defer w.restoreStyle(previous)
	w.arguments(args)
}

func (w *writer) scriptArguments(args [][]latex.Node) {
	w.styleArguments(min(w.style+2, scriptScriptStyle), args)
}

func (w *writer) fractionArguments(name string, args [][]latex.Node) {
	style := min(w.style+1, scriptScriptStyle)
	switch name {
	case `\dfrac`:
		style = textStyle
	case `\tfrac`:
		style = scriptStyle
	}
	w.styleArguments(style, args)
}

func (w *writer) restoreStyle(style mathStyle) { w.style = style }

type atomClass uint8

const (
	atomNone atomClass = iota
	atomOrd
	atomOperator
	atomBinary
	atomRelation
	atomOpen
	atomClose
	atomPunctuation
	atomInner
)

func relationSpace(nodes []latex.Node, index, step int) string {
	for i := index + step; i >= 0 && i < len(nodes); i += step {
		if _, ok := nodes[i].(latex.Space); ok {
			continue
		}
		class := classifyAtom(nodes[i])
		if step < 0 {
			switch class {
			case atomOrd, atomOperator, atomBinary, atomClose, atomInner:
				return "0.2778em"
			case atomPunctuation:
				return "0.1667em"
			}
			return "0em"
		}
		switch class {
		case atomOrd, atomOperator, atomBinary, atomOpen, atomInner:
			return "0.2778em"
		default:
			return "0em"
		}
	}
	return "0em"
}

func classifyAtom(node latex.Node) atomClass {
	if _, ok := relationBase(node); ok {
		return atomRelation
	}
	if binaryBase(node) {
		return atomBinary
	}
	switch node := node.(type) {
	case latex.Sup:
		return classifyAtom(node.Base)
	case latex.Sub:
		return classifyAtom(node.Base)
	case latex.SubSup:
		return classifyAtom(node.Base)
	case latex.Delimited:
		return atomInner
	case latex.Operator:
		switch string(node) {
		case "=", "<", ">", ":":
			return atomRelation
		case "(", "[", `\{`:
			return atomOpen
		case ")", "]", `\}`:
			return atomClose
		case ",", ";":
			return atomPunctuation
		case "+", "-", "*":
			return atomBinary
		}
	case latex.Command:
		if commandIsRelation(node.Name) {
			return atomRelation
		}
		if commandIsOperator(node.Name) {
			return atomOperator
		}
		if commandIsBinary(node.Name) {
			return atomBinary
		}
		if _, form, ok := bigDelimiter(node.Name); ok {
			switch form {
			case "prefix":
				return atomOpen
			case "postfix":
				return atomClose
			}
		}
		switch node.Name {
		case `\langle`, `\lfloor`, `\lceil`, `\lVert`, `\lvert`, `\lbrace`, `\{`:
			return atomOpen
		case `\rangle`, `\rfloor`, `\rceil`, `\rVert`, `\rvert`, `\rbrace`, `\}`:
			return atomClose
		}
	}
	return atomOrd
}

func relationBase(node latex.Node) (latex.Command, bool) {
	switch node := node.(type) {
	case latex.Command:
		_, form, ok := bigDelimiter(node.Name)
		return node, node.Name == `\mathrel` || ok && form == "infix"
	case latex.Sup:
		return relationBase(node.Base)
	case latex.Sub:
		return relationBase(node.Base)
	case latex.SubSup:
		return relationBase(node.Base)
	default:
		return latex.Command{}, false
	}
}

func binaryBase(node latex.Node) bool {
	switch node := node.(type) {
	case latex.Command:
		return node.Name == `\mathbin` || node.Name == `\triangleright` || node.Name == `\triangleleft`
	case latex.Sup:
		return binaryBase(node.Base)
	case latex.Sub:
		return binaryBase(node.Base)
	case latex.SubSup:
		return binaryBase(node.Base)
	default:
		return false
	}
}

func normalizedAtomClasses(nodes []latex.Node, initial atomClass) []atomClass {
	classes := make([]atomClass, len(nodes))
	for i, node := range nodes {
		if !isMathSpace(node) {
			classes[i] = classifyAtom(node)
		}
	}
	previous := initial
	for i, class := range classes {
		if class == atomNone {
			continue
		}
		if class == atomBinary && (previous == atomNone || previous == atomOperator || previous == atomBinary ||
			previous == atomRelation || previous == atomOpen || previous == atomPunctuation) {
			classes[i] = atomOrd
		}
		previous = classes[i]
	}
	next := atomNone
	for i := len(classes) - 1; i >= 0; i-- {
		class := classes[i]
		if class == atomNone {
			continue
		}
		if class == atomBinary && (next == atomNone || next == atomRelation || next == atomClose || next == atomPunctuation) {
			classes[i] = atomOrd
		}
		next = classes[i]
	}
	return classes
}

func isMathSpace(node latex.Node) bool {
	switch node := node.(type) {
	case latex.Space:
		return true
	case latex.Command:
		switch node.Name {
		case `\quad`, `\qquad`, `\enspace`, `\hspace`:
			return true
		}
	case latex.Operator:
		switch string(node) {
		case `\,`, `\;`, `\:`, `\!`, `\ `:
			return true
		}
	}
	return false
}

func binarySpaces(classes []atomClass, index int) (string, string) {
	if classes[index] != atomBinary {
		return "0em", "0em"
	}
	return "0.2222em", "0.2222em"
}

func (w *writer) binaryNode(node latex.Node, leftSpace, rightSpace string) {
	if w.style >= scriptStyle {
		leftSpace = "0em"
		rightSpace = "0em"
	}
	if leftSpace != "0em" {
		w.raw(`<mspace width="` + leftSpace + `"/>`)
	}
	w.binaryNucleus(node)
	if rightSpace != "0em" {
		w.raw(`<mspace width="` + rightSpace + `"/>`)
	}
}

func (w *writer) binaryNucleus(node latex.Node) {
	switch node := node.(type) {
	case latex.Operator:
		w.binaryOperator(string(node))
	case latex.Command:
		if value, ok := namedOperator(node.Name); ok {
			w.binaryOperator(value)
		} else {
			w.command(node)
		}
	case latex.Sup:
		w.raw("<msup>")
		w.binaryNucleus(node.Base)
		w.script(node.Script)
		w.raw("</msup>")
	case latex.Sub:
		w.raw("<msub>")
		w.binaryNucleus(node.Base)
		w.script(node.Script)
		w.raw("</msub>")
	case latex.SubSup:
		w.raw("<msubsup>")
		w.binaryNucleus(node.Base)
		w.script(node.Sub)
		w.script(node.Sup)
		w.raw("</msubsup>")
	}
}

func (w *writer) relationNode(node latex.Node, leftSpace, rightSpace string) {
	if w.style >= scriptStyle {
		leftSpace = "0em"
		rightSpace = "0em"
	}
	if leftSpace != "0em" {
		w.raw(`<mspace width="` + leftSpace + `"/>`)
	}
	w.relationNucleus(node)
	if rightSpace != "0em" {
		w.raw(`<mspace width="` + rightSpace + `"/>`)
	}
}

func (w *writer) relationNucleus(node latex.Node) {
	switch node := node.(type) {
	case latex.Operator:
		w.binaryOperator(string(node))
	case latex.Command:
		if node.Name == `\mathrel` {
			w.mathrel(node, "0em", "0em")
		} else if value, ok := namedOperator(node.Name); ok {
			w.binaryOperator(value)
		} else if (node.Name == `\not` || node.Name == `\centernot`) && len(node.Args[0]) == 1 {
			if value, ok := operatorText(node.Args[0][0]); ok {
				w.binaryOperator(negatedOperator(value))
			} else {
				w.command(node)
			}
		} else {
			w.command(node)
		}
	case latex.Sup:
		w.raw("<msup>")
		w.relationNucleus(node.Base)
		w.script(node.Script)
		w.raw("</msup>")
	case latex.Sub:
		w.raw("<msub>")
		w.relationNucleus(node.Base)
		w.script(node.Script)
		w.raw("</msub>")
	case latex.SubSup:
		w.raw("<msubsup>")
		w.relationNucleus(node.Base)
		w.script(node.Sub)
		w.script(node.Sup)
		w.raw("</msubsup>")
	}
}

func commandIsOperator(name string) bool {
	switch name {
	case `\sum`, `\prod`, `\int`, `\oint`, `\iint`, `\iiint`, `\bigcup`, `\bigsqcup`,
		`\lim`, `\limsup`, `\liminf`, `\varlimsup`, `\varliminf`, `\sup`, `\inf`, `\det`, `\Pr`, `\operatorname*`,
		`\bigoplus`, `\bigotimes`, `\bigcap`, `\bigvee`, `\bigwedge`, `\coprod`,
		`\gcd`, `\log`, `\lg`, `\ln`, `\exp`, `\min`, `\max`, `\deg`, `\dim`, `\ker`, `\hom`, `\arg`,
		`\sin`, `\cos`, `\tan`, `\sec`, `\csc`, `\cot`, `\sinh`, `\cosh`, `\tanh`, `\arcsin`, `\arccos`, `\arctan`,
		`\operatorname`:
		return true
	default:
		return false
	}
}

func commandIsBinary(name string) bool {
	switch name {
	case `\pm`, `\mp`, `\times`, `\div`, `\cdot`, `\circ`, `\otimes`, `\oplus`, `\ominus`, `\odot`, `\rtimes`, `\ltimes`,
		`\cup`, `\sqcup`, `\cap`, `\sqcap`, `\uplus`, `\amalg`, `\setminus`, `\wedge`, `\land`, `\vee`, `\lor`,
		`\star`, `\ast`, `\bullet`, `\dagger`, `\triangleright`, `\triangleleft`:
		return true
	default:
		return false
	}
}

func commandIsRelation(name string) bool {
	switch name {
	case `\leq`, `\le`, `\geq`, `\ge`, `\leqslant`, `\geqslant`, `\lt`, `\gt`, `\neq`, `\ne`, `\approx`, `\asymp`,
		`\sim`, `\simeq`, `\gg`, `\ll`, `\gtrsim`, `\lesssim`, `\equiv`, `\cong`, `\propto`, `\doteq`, `\coloneqq`,
		`\prec`, `\succ`, `\preceq`, `\succeq`,
		`\in`, `\ni`, `\notin`, `\subset`, `\subseteq`, `\subsetneq`, `\supset`, `\supseteq`, `\supsetneq`, `\sqsubseteq`,
		`\smile`, `\mid`, `\nmid`, `\vert`, `\perp`, `\parallel`, `\nparallel`, `\vdash`, `\models`, `\dashv`,
		`\not`, `\centernot`, `\uparrow`, `\downarrow`, `\updownarrow`, `\Uparrow`, `\Downarrow`, `\Updownarrow`,
		`\rightarrow`, `\to`, `\leftarrow`, `\gets`, `\nearrow`, `\searrow`, `\nwarrow`, `\swarrow`,
		`\longrightarrow`, `\longleftarrow`, `\leftrightarrow`, `\longleftrightarrow`,
		`\hookrightarrow`, `\hookleftarrow`, `\twoheadrightarrow`, `\rightarrowtail`, `\rightleftharpoons`,
		`\rightsquigarrow`, `\leadsto`, `\leftsquigarrow`, `\mapsto`, `\longmapsto`, `\Rightarrow`,
		`\Longrightarrow`, `\implies`, `\Leftarrow`, `\Longleftarrow`, `\impliedby`, `\Leftrightarrow`,
		`\Longleftrightarrow`, `\iff`, `\stackrel`:
		return true
	default:
		return false
	}
}

func limitOperatorBase(node latex.Node) bool {
	switch node := node.(type) {
	case latex.Sup:
		return limitOperatorBase(node.Base)
	case latex.Sub:
		return limitOperatorBase(node.Base)
	case latex.SubSup:
		return limitOperatorBase(node.Base)
	case latex.Command:
		return isLimitFunction(node.Name) || isBigOperator(node.Name)
	default:
		return false
	}
}

// isLimitFunction reports named functions that take
// limits in display style.
func isLimitFunction(name string) bool {
	switch name {
	case `\lim`, `\limsup`, `\liminf`, `\varlimsup`, `\varliminf`, `\sup`, `\inf`, `\max`, `\min`, `\det`, `\Pr`,
		`\operatorname*`:
		return true
	default:
		return false
	}
}

// isBigOperator reports n-ary operators that take limits
// in display style, as \bigoplus does.
func isBigOperator(name string) bool {
	switch name {
	case `\bigoplus`, `\bigotimes`, `\bigcap`, `\bigvee`, `\bigwedge`, `\coprod`:
		return true
	default:
		return false
	}
}

// Only the new limit operators use explicit Op glue. Other operators retain
// their existing spacing.
func limitOperatorSpaces(classes []atomClass, index int, initial atomClass) (string, string) {
	previous, next := initial, atomNone
	for i := index - 1; i >= 0; i-- {
		if classes[i] != atomNone {
			previous = classes[i]
			break
		}
	}
	for i := index + 1; i < len(classes); i++ {
		if classes[i] != atomNone {
			next = classes[i]
			break
		}
	}
	left, right := "0em", "0em"
	if previous == atomOrd || previous == atomClose || previous == atomInner {
		left = "0.1667em"
	}
	if next == atomOrd || next == atomOperator || next == atomInner {
		right = "0.1667em"
	}
	return left, right
}

func braceBase(node latex.Node) (latex.Command, bool) {
	command, ok := node.(latex.Command)
	return command, ok && (command.Name == `\underbrace` || command.Name == `\overbrace`)
}

func (w *writer) element(name, text string) {
	w.raw("<" + name + ">")
	w.text(text)
	w.raw("</" + name + ">")
}

func (w *writer) operator(op string) {
	if op == `\ ` {
		w.raw(`<mspace width="0.3333em"/>`)
		return
	}
	if replacement, ok := special(op); ok {
		if replacement != "" {
			w.element("mo", replacement)
		}
		return
	}
	if op == "(" || op == ")" || op == "[" || op == "]" {
		w.raw(`<mo stretchy="false">`)
		w.text(op)
		w.raw(`</mo>`)
		return
	}
	w.element("mo", op)
}

func (w *writer) delimiter(delimiter string) {
	delimiter = delimiterText(delimiter)
	w.raw("<mo>")
	if delimiter != "." {
		w.text(delimiter)
	}
	w.raw("</mo>")
}

func delimiterText(delimiter string) string {
	if replacement, ok := special(delimiter); ok {
		return replacement
	}
	if replacement, ok := namedOperator(delimiter); ok {
		return replacement
	}
	return delimiter
}

func (w *writer) command(command latex.Command) {
	switch command.Name {
	case `\frac`, `\dfrac`, `\tfrac`:
		w.raw("<mfrac>")
		w.fractionArguments(command.Name, command.Args)
		w.raw("</mfrac>")
	case `\binom`, `\dbinom`, `\tbinom`:
		w.raw(`<mrow><mo>(</mo><mfrac linethickness="0">`)
		w.fractionArguments(strings.Replace(command.Name, "binom", "frac", 1), command.Args)
		w.raw("</mfrac><mo>)</mo></mrow>")
	case `\sqrt`:
		if len(command.OptArgs) > 0 {
			w.raw("<mroot>")
			w.nodes(command.Args[0])
			w.script(latex.List(command.OptArgs[0]))
			w.raw("</mroot>")
		} else {
			w.raw("<msqrt>")
			w.arguments(command.Args)
			w.raw("</msqrt>")
		}
	case `\big`, `\Big`, `\bigg`, `\Bigg`,
		`\bigl`, `\Bigl`, `\biggl`, `\Biggl`,
		`\bigr`, `\Bigr`, `\biggr`, `\Biggr`,
		`\bigm`, `\Bigm`, `\biggm`, `\Biggm`:
		size, form, _ := bigDelimiter(command.Name)
		switch form {
		case "":
			w.raw(`<mo fence="true" stretchy="true" lspace="0em" rspace="0em"`)
		case "infix":
			// The relation spaces are written around it.
			w.raw(`<mo fence="true" form="infix" stretchy="true" lspace="0em" rspace="0em"`)
		default:
			w.raw(`<mo fence="true" form="` + form + `" stretchy="true"`)
		}
		w.raw(` minsize="` + size + `" maxsize="` + size + `">`)
		w.delimiterArguments(command.Args)
		w.raw("</mo>")
	case `\middle`:
		w.raw(`<mo fence="true" stretchy="true">`)
		w.delimiterArguments(command.Args)
		w.raw("</mo>")
	case `\not`, `\centernot`:
		w.negation(command.Args)
	case `\boxed`:
		w.raw(`<menclose notation="box"><mrow>`)
		w.arguments(command.Args)
		w.raw("</mrow></menclose>")
	case `\phantom`:
		w.raw("<mphantom>")
		w.arguments(command.Args)
		w.raw("</mphantom>")
	case `\hphantom`:
		w.raw(`<mpadded height="0em" depth="0em"><mphantom>`)
		w.arguments(command.Args)
		w.raw("</mphantom></mpadded>")
	case `\vphantom`:
		w.raw(`<mpadded width="0em"><mphantom>`)
		w.arguments(command.Args)
		w.raw("</mphantom></mpadded>")
	case `\enspace`:
		w.raw(`<mspace width="0.5em"/>`)
	case `\hspace`:
		if width, ok := emLength(command.Args[0]); ok {
			w.raw(`<mspace width="` + width + `"/>`)
		} else {
			w.unknown(command)
		}
	case `\xmapsto`:
		w.raw(`<mover><mo stretchy="true">⟼</mo><mrow>`)
		w.scriptArguments(command.Args)
		w.raw("</mrow></mover>")
	case `\xrightarrow`, `\xleftarrow`:
		arrow := "→"
		if command.Name == `\xleftarrow` {
			arrow = "←"
		}
		if len(command.OptArgs) > 0 {
			w.raw(`<munderover><mo stretchy="true">` + arrow + `</mo><mrow>`)
			w.scriptArguments(command.OptArgs)
			w.raw("</mrow><mrow>")
		} else {
			w.raw(`<mover><mo stretchy="true">` + arrow + `</mo><mrow>`)
		}
		w.scriptArguments(command.Args)
		if len(command.OptArgs) > 0 {
			w.raw("</mrow></munderover>")
		} else {
			w.raw("</mrow></mover>")
		}
	case `\overset`, `\stackrel`, `\underset`:
		element := "mover"
		if command.Name == `\underset` {
			element = "munder"
		}
		w.raw("<" + element + ">")
		w.nodes(command.Args[1])
		w.script(latex.List(command.Args[0]))
		w.raw("</" + element + ">")
	case `\overrightarrow`:
		w.raw(`<mover accent="true">`)
		w.arguments(command.Args)
		w.raw(`<mo stretchy="true">→</mo></mover>`)
	case `\overline`, `\bar`, `\hat`, `\vec`, `\dot`, `\ddot`, `\tilde`, `\check`, `\breve`, `\acute`, `\grave`:
		accent := mapAccent(command.Name)
		w.raw("<mover><mrow>")
		w.arguments(command.Args)
		w.raw("</mrow>")
		w.element("mo", accent)
		w.raw("</mover>")
	case `\widehat`:
		w.raw(`<mover accent="true">`)
		w.arguments(command.Args)
		w.raw(`<mo stretchy="true">^</mo></mover>`)
	case `\widetilde`:
		w.raw("<mover><mrow>")
		for _, node := range command.Args[0] {
			w.node(node)
		}
		w.raw(`</mrow><mo stretchy="true">~</mo></mover>`)
	case `\underline`:
		w.raw("<munder><mrow>")
		w.arguments(command.Args)
		w.raw("</mrow><mo>_</mo></munder>")
	case `\underbrace`, `\overbrace`:
		w.brace(command)
	case `\textit`:
		w.raw(`<mtext mathvariant="italic">`)
		w.textArguments(command.Args)
		w.raw("</mtext>")
	case `\textbf`:
		w.raw(`<mtext mathvariant="bold">`)
		w.textArguments(command.Args)
		w.raw("</mtext>")
	case `\texttt`:
		w.raw(`<mtext style="font-family: monospace">`)
		w.textArguments(command.Args)
		w.raw("</mtext>")
	case `\text`, `\textmd`, `\textrm`, `\mathrm`:
		w.raw("<mtext>")
		w.textArguments(command.Args)
		w.raw("</mtext>")
	case `\operatorname`:
		w.raw("<mo>")
		w.textArguments(command.Args)
		w.raw("</mo>")
	case `\mathcal`, `\mathscr`:
		w.mathVariant(command.Args, script)
	case `\mathbb`:
		w.mathVariant(command.Args, doubleStruck)
	case `\mathsf`:
		w.mathVariant(command.Args, sansSerif)
	case `\mathbf`:
		w.mathVariant(command.Args, bold)
	case `\mathit`:
		w.mathVariant(command.Args, italic)
	case `\mathfrak`:
		w.mathVariant(command.Args, fraktur)
	case `\mathtt`:
		w.mathVariant(command.Args, monospace)
	case `\boldsymbol`:
		w.mathVariant(command.Args, boldItalic)
	case `\rm`:
		previous := w.upright
		w.upright = true
		w.arguments(command.Args)
		w.upright = previous
	case `\triangle`, `\neg`, `\lnot`, `\Box`, `\Diamond`:
		value, _ := namedOperator(command.Name)
		w.raw(`<mo lspace="0em" rspace="0em">`)
		w.text(value)
		w.raw("</mo>")
	case `\triangleright`, `\triangleleft`:
		value, _ := namedOperator(command.Name)
		w.binaryOperator(value)
	case `\lVert`, `\rVert`, `\lvert`, `\rvert`:
		form := "prefix"
		if command.Name[1] == 'r' {
			form = "postfix"
		}
		value, _ := special(command.Name)
		w.raw(`<mo fence="true" form="` + form + `" stretchy="false" lspace="0em" rspace="0em">` + value + `</mo>`)
	case `\lim`, `\limsup`, `\liminf`, `\sup`, `\inf`, `\max`, `\min`, `\det`, `\Pr`, `\operatorname*`:
		w.raw(`<mo form="prefix" largeop="false" movablelimits="true" lspace="0em" rspace="0em">`)
		switch command.Name {
		case `\limsup`:
			w.text("lim\u2009sup")
		case `\liminf`:
			w.text("lim\u2009inf")
		case `\operatorname*`:
			w.textArguments(command.Args)
		default:
			w.text(command.Name[1:])
		}
		w.raw(`</mo>`)
	case `\varlimsup`, `\varliminf`:
		// Limits attach to the whole embellished operator.
		lim := `<mo form="prefix" largeop="false" movablelimits="true" lspace="0em" rspace="0em">lim</mo>`
		if command.Name == `\varlimsup` {
			w.raw("<mover>" + lim + "<mo>¯</mo></mover>")
		} else {
			w.raw("<munder>" + lim + "<mo>_</mo></munder>")
		}
	case `\bigoplus`, `\bigotimes`, `\bigcap`, `\bigvee`, `\bigwedge`, `\coprod`:
		value, _ := namedOperator(command.Name)
		w.raw(`<mo form="prefix" largeop="true" movablelimits="true" lspace="0em" rspace="0em">` + value + `</mo>`)
	case `\bigsqcup`:
		w.raw(`<mo form="prefix" largeop="true" movablelimits="true">⨆</mo>`)
	case `\mathrel`:
		w.mathrel(command, "0em", "0em")
	case `\mathbin`:
		w.mathbin(command)
	case `\mod`, `\bmod`:
		w.element("mo", "mod")
		w.arguments(command.Args)
	case `\gcd`, `\log`, `\lg`, `\ln`, `\exp`, `\deg`, `\dim`, `\ker`, `\hom`, `\arg`,
		`\sin`, `\cos`, `\tan`, `\sec`, `\csc`, `\cot`, `\sinh`, `\cosh`, `\tanh`, `\arcsin`, `\arccos`, `\arctan`:
		w.element("mo", command.Name[1:])
		w.arguments(command.Args)
	case `\pmod`:
		w.raw("<mrow><mo>(</mo><mo>mod</mo>")
		w.arguments(command.Args)
		w.raw("<mo>)</mo></mrow>")
	case `\substack`:
		w.substack(command.Args[0])
	case `\eqref`:
		w.raw("<mtext>(</mtext>")
		w.argText(command.Args[0])
		w.raw("<mtext>)</mtext>")
	case `\label`, `\tag`:
		w.arguments(command.Args)
	default:
		if value, ok := greek(command.Name); ok {
			w.element("mi", value)
		} else if value, ok := letterlike(command.Name); ok {
			w.element("mi", value)
		} else if value, ok := namedOperator(command.Name); ok {
			w.element("mo", value)
		} else if value, ok := special(command.Name); ok {
			w.element("mo", value)
		} else {
			w.unknown(command)
		}
	}
}

func (w *writer) unknown(command latex.Command) {
	w.raw("<merror><mtext>")
	w.text(command.Name)
	w.raw("</mtext></merror>")
	w.arguments(command.Args)
}

// emLength reports an argument such as 0.5em as an
// MathML length. Other units are not converted.
func emLength(nodes []latex.Node) (string, bool) {
	var text strings.Builder
	for _, node := range nodes {
		switch node := node.(type) {
		case latex.Number:
			text.WriteString(string(node))
		case latex.Letter:
			text.WriteString(string(node))
		case latex.Operator:
			text.WriteString(string(node))
		case latex.Space:
		default:
			return "", false
		}
	}
	number, ok := strings.CutSuffix(text.String(), "em")
	if !ok {
		return "", false
	}
	width, err := strconv.ParseFloat(number, 64)
	if err != nil || width < 0 {
		return "", false
	}
	return strconv.FormatFloat(width, 'f', -1, 64) + "em", true
}

// bigDelimiter reports the size and form of commands
// like \Bigl. The sizes follow plain TeX's 8.5pt,
// 11.5pt, 14.5pt, and 17.5pt, scaled so \big is 1.2em.
func bigDelimiter(name string) (size, form string, ok bool) {
	base := name
	switch {
	case strings.HasSuffix(name, "l"):
		base, form = name[:len(name)-1], "prefix"
	case strings.HasSuffix(name, "r"):
		base, form = name[:len(name)-1], "postfix"
	case strings.HasSuffix(name, "m"):
		base, form = name[:len(name)-1], "infix"
	}
	switch base {
	case `\big`:
		size = "1.2em"
	case `\Big`:
		size = "1.623em"
	case `\bigg`:
		size = "2.047em"
	case `\Bigg`:
		size = "2.471em"
	default:
		return "", "", false
	}
	return size, form, true
}

func (w *writer) brace(command latex.Command) {
	if command.Name == `\overbrace` {
		w.raw(`<mover accent="true"><mrow>`)
	} else {
		w.raw(`<munder accentunder="true"><mrow>`)
	}
	for _, arg := range command.Args {
		for _, node := range arg {
			w.node(node)
		}
	}
	if command.Name == `\overbrace` {
		w.raw(`</mrow><mo stretchy="true">⏞</mo></mover>`)
	} else {
		w.raw(`</mrow><mo stretchy="true">⏟</mo></munder>`)
	}
}

func (w *writer) arguments(args [][]latex.Node) {
	for _, arg := range args {
		w.nodes(arg)
	}
}

func (w *writer) delimiterArguments(args [][]latex.Node) {
	for _, arg := range args {
		for _, node := range arg {
			op, ok := node.(latex.Operator)
			if !ok {
				continue
			}
			delimiter := delimiterText(string(op))
			if delimiter != "." {
				w.text(delimiter)
			}
		}
	}
}

func (w *writer) negation(args [][]latex.Node) {
	if len(args) == 1 && len(args[0]) == 1 {
		if value, ok := operatorText(args[0][0]); ok {
			w.element("mo", negatedOperator(value))
			return
		}
	}
	w.raw(`<menclose notation="updiagonalstrike">`)
	w.arguments(args)
	w.raw(`</menclose>`)
}

func operatorText(node latex.Node) (string, bool) {
	switch node := node.(type) {
	case latex.Operator:
		return string(node), true
	case latex.Command:
		return namedOperator(node.Name)
	default:
		return "", false
	}
}

func negatedOperator(value string) string {
	switch value {
	case "=":
		return "≠"
	case "<":
		return "≮"
	case ">":
		return "≯"
	case "≤":
		return "≰"
	case "≥":
		return "≱"
	case "≅":
		return "≇"
	case "≈":
		return "≉"
	case "≡":
		return "≢"
	case "∈":
		return "∉"
	case "⊂":
		return "⊄"
	case "⊆":
		return "⊈"
	case "⊃":
		return "⊅"
	case "⊇":
		return "⊉"
	case "→":
		return "↛"
	case "←":
		return "↚"
	case "⇒":
		return "⇏"
	case "⇐":
		return "⇍"
	default:
		return value + "̸"
	}
}

func (w *writer) mathbin(command latex.Command) {
	if text, ok := binaryOperatorText(command.Args[0]); ok {
		w.binaryOperator(text)
		return
	}
	w.raw("<mrow>")
	w.arguments(command.Args)
	w.raw("</mrow>")
}

func (w *writer) binaryOperator(text string) {
	w.raw(`<mo form="infix" fence="false" separator="false" stretchy="false" lspace="0em" rspace="0em">`)
	w.text(text)
	w.raw("</mo>")
}

func (w *writer) mathrel(command latex.Command, leftSpace, rightSpace string) {
	if w.style >= scriptStyle {
		leftSpace = "0em"
		rightSpace = "0em"
	}
	if text, ok := relationText(command.Args[0]); ok {
		w.raw(`<mo form="infix" fence="false" separator="false" stretchy="false" lspace="` + leftSpace + `" rspace="` + rightSpace + `">`)
		w.text(text)
		w.raw("</mo>")
		return
	}
	w.raw("<mrow>")
	if leftSpace != "0em" {
		w.raw(`<mspace width="` + leftSpace + `"/>`)
	}
	w.arguments(command.Args)
	if rightSpace != "0em" {
		w.raw(`<mspace width="` + rightSpace + `"/>`)
	}
	w.raw("</mrow>")
}

func binaryOperatorText(nodes []latex.Node) (string, bool) {
	if len(nodes) != 1 {
		return "", false
	}
	switch node := nodes[0].(type) {
	case latex.Operator:
		return delimiterText(string(node)), true
	case latex.Command:
		return namedOperator(node.Name)
	default:
		return "", false
	}
}

func relationText(nodes []latex.Node) (string, bool) {
	var text bytes.Buffer
	for _, node := range nodes {
		switch node := node.(type) {
		case latex.Letter:
			text.WriteString(string(node))
		case latex.Number:
			text.WriteString(string(node))
		case latex.Operator:
			text.WriteString(delimiterText(string(node)))
		case latex.Space:
			text.WriteByte(' ')
		case latex.List:
			value, ok := relationText(node)
			if !ok {
				return "", false
			}
			text.WriteString(value)
		case latex.Command:
			value, ok := namedOperator(node.Name)
			if !ok {
				value, ok = greek(node.Name)
			}
			if !ok {
				value, ok = letterlike(node.Name)
			}
			if !ok {
				return "", false
			}
			text.WriteString(value)
		default:
			return "", false
		}
	}
	return text.String(), true
}

func (w *writer) textArguments(args [][]latex.Node) {
	for _, arg := range args {
		w.argText(arg)
	}
}

func (w *writer) argText(nodes []latex.Node) {
	for _, node := range nodes {
		switch node := node.(type) {
		case latex.Letter:
			w.text(string(node))
		case latex.Number:
			w.text(string(node))
		case latex.Operator:
			w.text(string(node))
		case latex.Space:
			w.text(" ")
		case latex.List:
			w.argText(node)
		default:
			w.node(node)
		}
	}
}

func (w *writer) mathVariant(args [][]latex.Node, transform func(rune) rune) {
	w.raw("<mrow>")
	for _, arg := range args {
		for _, node := range variantNodes(arg, transform) {
			w.node(node)
		}
	}
	w.raw("</mrow>")
}

func variantNodes(nodes []latex.Node, transform func(rune) rune) []latex.Node {
	result := make([]latex.Node, len(nodes))
	for i, node := range nodes {
		result[i] = variantNode(node, transform)
	}
	return result
}

func variantNode(node latex.Node, transform func(rune) rune) latex.Node {
	switch node := node.(type) {
	case latex.Letter:
		letters := []rune(node)
		for i, r := range letters {
			letters[i] = transform(r)
		}
		return latex.Letter(letters)
	case latex.Number:
		digits := []rune(node)
		for i, r := range digits {
			digits[i] = transform(r)
		}
		return latex.Number(digits)
	case latex.List:
		return latex.List(variantNodes(node, transform))
	case latex.Sup:
		return latex.Sup{Base: variantNode(node.Base, transform), Script: variantNode(node.Script, transform)}
	case latex.Sub:
		return latex.Sub{Base: variantNode(node.Base, transform), Script: variantNode(node.Script, transform)}
	case latex.SubSup:
		return latex.SubSup{
			Base: variantNode(node.Base, transform),
			Sub:  variantNode(node.Sub, transform),
			Sup:  variantNode(node.Sup, transform),
		}
	case latex.Delimited:
		node.Body = variantNodes(node.Body, transform)
		return node
	case latex.Env:
		node.Body = variantNodes(node.Body, transform)
		return node
	case latex.Command:
		if commandSetsMathVariant(node.Name) {
			return node
		}
		if value, ok := greek(node.Name); ok {
			// Only \boldsymbol maps Greek letters.
			if letter := variantNode(latex.Letter(value), transform); letter != latex.Letter(value) {
				return letter
			}
		}
		node.Args = variantArguments(node.Args, transform)
		node.OptArgs = variantArguments(node.OptArgs, transform)
		return node
	default:
		return node
	}
}

func variantArguments(args [][]latex.Node, transform func(rune) rune) [][]latex.Node {
	result := make([][]latex.Node, len(args))
	for i, arg := range args {
		result[i] = variantNodes(arg, transform)
	}
	return result
}

func commandSetsMathVariant(name string) bool {
	switch name {
	case `\mathcal`, `\mathscr`, `\mathbb`, `\mathfrak`, `\mathsf`, `\mathrm`, `\mathbf`, `\mathit`, `\mathtt`,
		`\boldsymbol`, `\rm`, `\operatorname`, `\operatorname*`,
		`\text`, `\textit`, `\textbf`, `\textmd`, `\textrm`, `\texttt`:
		return true
	default:
		return false
	}
}

func (w *writer) environment(environment latex.Env) {
	if environment.Name == "aligned" {
		w.aligned(environment.Body)
		return
	}
	switch environment.Name {
	case "matrix":
		w.matrix(environment.Body, "", "")
		return
	case "pmatrix":
		w.matrix(environment.Body, "(", ")")
		return
	case "bmatrix":
		w.matrix(environment.Body, "[", "]")
		return
	case "vmatrix":
		w.matrix(environment.Body, "|", "|")
		return
	}
	if environment.Name != "cases" {
		w.nodes(environment.Body)
		return
	}
	w.raw(`<mrow><mo>{</mo><mtable columnalign="left left">`)
	for _, row := range splitOnLineBreak(environment.Body) {
		w.raw("<mtr>")
		for _, column := range splitOnAmpersand(row) {
			w.raw("<mtd>")
			w.nodes(column)
			w.raw("</mtd>")
		}
		w.raw("</mtr>")
	}
	w.raw("</mtable></mrow>")
}

func (w *writer) matrix(nodes []latex.Node, open, close string) {
	if open != "" {
		w.raw("<mrow>")
		w.element("mo", open)
	}
	w.raw("<mtable>")
	for _, row := range splitOnLineBreak(nodes) {
		w.raw("<mtr>")
		for _, column := range splitOnAmpersand(row) {
			w.raw("<mtd>")
			w.nodes(column)
			w.raw("</mtd>")
		}
		w.raw("</mtr>")
	}
	w.raw("</mtable>")
	if close != "" {
		w.element("mo", close)
		w.raw("</mrow>")
	}
}

func (w *writer) aligned(nodes []latex.Node) {
	rows := splitOnLineBreak(nodes)
	cells := make([][][]latex.Node, len(rows))
	columns := 2
	for i, row := range rows {
		cells[i] = splitOnAmpersand(row)
		columns = max(columns, len(cells[i]))
	}
	columns += columns % 2
	previous := w.style
	w.style = displayStyle
	defer w.restoreStyle(previous)
	// MathML Core resets table style; an outer mstyle is not enough.
	w.raw(`<mtable class="aligned" displaystyle="true" scriptlevel="0">`)
	for _, row := range cells {
		w.raw(`<mtr>`)
		for i := range columns {
			var cell []latex.Node
			if i < len(row) {
				cell = row[i]
			}
			initial := atomNone
			if i%2 == 1 {
				initial = atomOrd
			}
			w.raw(`<mtd>`)
			w.nodesAfter(cell, initial)
			w.raw(`</mtd>`)
		}
		w.raw(`</mtr>`)
	}
	w.raw(`</mtable>`)
}

func (w *writer) substack(nodes []latex.Node) {
	w.raw(`<mtable rowspacing="0.1em" columnalign="center">`)
	for _, row := range splitOnLineBreak(nodes) {
		w.raw("<mtr><mtd>")
		w.nodes(row)
		w.raw("</mtd></mtr>")
	}
	w.raw("</mtable>")
}

func special(command string) (string, bool) {
	switch command {
	case `\{`, `\lbrace`:
		return "{", true
	case `\}`, `\rbrace`:
		return "}", true
	case `\lparen`:
		return "(", true
	case `\rparen`:
		return ")", true
	case `\lbrack`:
		return "[", true
	case `\rbrack`:
		return "]", true
	case `\|`, `\Vert`, `\lVert`, `\rVert`:
		return "‖", true
	case `\vert`, `\lvert`, `\rvert`:
		return "|", true
	case `\langle`, `\lang`:
		return "⟨", true
	case `\rangle`, `\rang`:
		return "⟩", true
	case `\lt`:
		return "<", true
	case `\gt`:
		return ">", true
	case `\lgroup`:
		return "⟮", true
	case `\rgroup`:
		return "⟯", true
	case `\lmoustache`:
		return "⎰", true
	case `\rmoustache`:
		return "⎱", true
	case `\ulcorner`:
		return "⌜", true
	case `\urcorner`:
		return "⌝", true
	case `\llcorner`:
		return "⌞", true
	case `\lrcorner`:
		return "⌟", true
	case `\llbracket`:
		return "⟦", true
	case `\rrbracket`:
		return "⟧", true
	case `\lBrace`:
		return "⦃", true
	case `\rBrace`:
		return "⦄", true
	case `\backslash`:
		return `\`, true
	case `\,`, `\;`, `\:`:
		return " ", true
	case `\!`:
		return "", true
	case `\\`:
		return "\n", true
	default:
		return "", false
	}
}

func greek(command string) (string, bool) {
	switch command {
	case `\alpha`:
		return "α", true
	case `\beta`:
		return "β", true
	case `\gamma`:
		return "γ", true
	case `\delta`:
		return "δ", true
	case `\epsilon`:
		return "ϵ", true
	case `\varepsilon`:
		return "ε", true
	case `\zeta`:
		return "ζ", true
	case `\eta`:
		return "η", true
	case `\theta`:
		return "θ", true
	case `\vartheta`:
		return "ϑ", true
	case `\iota`:
		return "ι", true
	case `\kappa`:
		return "κ", true
	case `\varkappa`:
		return "ϰ", true
	case `\lambda`:
		return "λ", true
	case `\mu`:
		return "μ", true
	case `\nu`:
		return "ν", true
	case `\xi`:
		return "ξ", true
	case `\pi`:
		return "π", true
	case `\varpi`:
		return "ϖ", true
	case `\rho`:
		return "ρ", true
	case `\varrho`:
		return "ϱ", true
	case `\sigma`:
		return "σ", true
	case `\varsigma`:
		return "ς", true
	case `\tau`:
		return "τ", true
	case `\upsilon`:
		return "υ", true
	case `\phi`:
		return "ϕ", true
	case `\varphi`:
		return "φ", true
	case `\chi`:
		return "χ", true
	case `\psi`:
		return "ψ", true
	case `\omega`:
		return "ω", true
	case `\Gamma`:
		return "Γ", true
	case `\Delta`:
		return "Δ", true
	case `\Theta`:
		return "Θ", true
	case `\Lambda`:
		return "Λ", true
	case `\Xi`:
		return "Ξ", true
	case `\Pi`:
		return "Π", true
	case `\Sigma`:
		return "Σ", true
	case `\Upsilon`:
		return "Υ", true
	case `\Phi`:
		return "Φ", true
	case `\Psi`:
		return "Ψ", true
	case `\Omega`:
		return "Ω", true
	default:
		return "", false
	}
}

func letterlike(command string) (string, bool) {
	switch command {
	case `\ell`:
		return "ℓ", true
	case `\hbar`:
		return "ℏ", true
	case `\aleph`:
		return "ℵ", true
	case `\Re`:
		return "ℜ", true
	case `\Im`:
		return "ℑ", true
	case `\wp`:
		return "℘", true
	case `\imath`:
		return "ı", true
	case `\jmath`:
		return "ȷ", true
	case `\top`:
		return "⊤", true
	case `\bot`:
		return "⊥", true
	case `\angle`:
		return "∠", true
	default:
		return "", false
	}
}

func namedOperator(command string) (string, bool) {
	switch command {
	case `\triangle`:
		return "△", true
	case `\neg`, `\lnot`:
		return "¬", true
	case `\Box`:
		return "□", true
	case `\Diamond`:
		return "◇", true
	case `\triangleright`:
		return "▷", true
	case `\triangleleft`:
		return "◁", true
	case `\pm`:
		return "±", true
	case `\mp`:
		return "∓", true
	case `\times`:
		return "×", true
	case `\div`:
		return "÷", true
	case `\cdot`:
		return "⋅", true
	case `\circ`:
		return "∘", true
	case `\star`:
		return "⋆", true
	case `\ast`:
		return "∗", true
	case `\bullet`:
		return "∙", true
	case `\dagger`:
		return "†", true
	case `\prime`:
		return "′", true
	case `\wedge`, `\land`:
		return "∧", true
	case `\vee`, `\lor`:
		return "∨", true
	case `\smile`:
		return "⌣", true
	case `\leq`, `\le`:
		return "≤", true
	case `\geq`, `\ge`:
		return "≥", true
	case `\leqslant`:
		return "⩽", true
	case `\geqslant`:
		return "⩾", true
	case `\neq`, `\ne`:
		return "≠", true
	case `\approx`:
		return "≈", true
	case `\asymp`:
		return "≍", true
	case `\sim`:
		return "∼", true
	case `\simeq`:
		return "≃", true
	case `\gg`:
		return "≫", true
	case `\ll`:
		return "≪", true
	case `\gtrsim`:
		return "≳", true
	case `\lesssim`:
		return "≲", true
	case `\equiv`:
		return "≡", true
	case `\cong`:
		return "≅", true
	case `\propto`:
		return "∝", true
	case `\doteq`:
		return "≐", true
	case `\coloneqq`:
		return "≔", true
	case `\prec`:
		return "≺", true
	case `\succ`:
		return "≻", true
	case `\preceq`:
		return "⪯", true
	case `\succeq`:
		return "⪰", true
	case `\oplus`:
		return "⊕", true
	case `\ominus`:
		return "⊖", true
	case `\otimes`:
		return "⊗", true
	case `\odot`:
		return "⊙", true
	case `\rtimes`:
		return "⋊", true
	case `\ltimes`:
		return "⋉", true
	case `\in`:
		return "∈", true
	case `\ni`:
		return "∋", true
	case `\notin`:
		return "∉", true
	case `\subset`:
		return "⊂", true
	case `\subseteq`:
		return "⊆", true
	case `\supset`:
		return "⊃", true
	case `\supseteq`:
		return "⊇", true
	case `\subsetneq`:
		return "⊊", true
	case `\supsetneq`:
		return "⊋", true
	case `\sqsubseteq`:
		return "⊑", true
	case `\cup`:
		return "∪", true
	case `\sqcup`:
		return "⊔", true
	case `\uplus`:
		return "⊎", true
	case `\amalg`:
		return "⨿", true
	case `\bigsqcup`:
		return "⨆", true
	case `\bigcup`:
		return "⋃", true
	case `\bigcap`:
		return "⋂", true
	case `\bigoplus`:
		return "⨁", true
	case `\bigotimes`:
		return "⨂", true
	case `\bigvee`:
		return "⋁", true
	case `\bigwedge`:
		return "⋀", true
	case `\coprod`:
		return "∐", true
	case `\cap`:
		return "∩", true
	case `\sqcap`:
		return "⊓", true
	case `\setminus`:
		return "∖", true
	case `\rightarrow`, `\to`:
		return "→", true
	case `\leftarrow`, `\gets`:
		return "←", true
	case `\nearrow`:
		return "↗", true
	case `\searrow`:
		return "↘", true
	case `\nwarrow`:
		return "↖", true
	case `\swarrow`:
		return "↙", true
	case `\longrightarrow`:
		return "⟶", true
	case `\longleftarrow`:
		return "⟵", true
	case `\hookrightarrow`:
		return "↪", true
	case `\hookleftarrow`:
		return "↩", true
	case `\twoheadrightarrow`:
		return "↠", true
	case `\rightarrowtail`:
		return "↣", true
	case `\rightleftharpoons`:
		return "⇌", true
	case `\leftrightarrow`:
		return "↔", true
	case `\longleftrightarrow`:
		return "⟷", true
	case `\rightsquigarrow`, `\leadsto`:
		return "⇝", true
	case `\leftsquigarrow`:
		return "⇜", true
	case `\mapsto`:
		return "↦", true
	case `\longmapsto`:
		return "⟼", true
	case `\Rightarrow`:
		return "⇒", true
	case `\Longrightarrow`, `\implies`:
		return "⟹", true
	case `\Leftarrow`:
		return "⇐", true
	case `\Longleftarrow`, `\impliedby`:
		return "⟸", true
	case `\Leftrightarrow`:
		return "⇔", true
	case `\Longleftrightarrow`, `\iff`:
		return "⟺", true
	case `\infty`:
		return "∞", true
	case `\partial`:
		return "∂", true
	case `\nabla`:
		return "∇", true
	case `\forall`:
		return "∀", true
	case `\exists`:
		return "∃", true
	case `\nexists`:
		return "∄", true
	case `\emptyset`, `\varnothing`:
		return "∅", true
	case `\mid`, `\vert`:
		return "∣", true
	case `\nmid`:
		return "∤", true
	case `\perp`:
		return "⟂", true
	case `\parallel`:
		return "∥", true
	case `\nparallel`:
		return "∦", true
	case `\vdash`:
		return "⊢", true
	case `\models`:
		return "⊨", true
	case `\dashv`:
		return "⊣", true
	case `\lVert`, `\rVert`:
		return "‖", true
	case `\langle`:
		return "⟨", true
	case `\rangle`:
		return "⟩", true
	case `\lfloor`:
		return "⌊", true
	case `\rfloor`:
		return "⌋", true
	case `\lceil`:
		return "⌈", true
	case `\rceil`:
		return "⌉", true
	case `\uparrow`:
		return "↑", true
	case `\downarrow`:
		return "↓", true
	case `\updownarrow`:
		return "↕", true
	case `\Uparrow`:
		return "⇑", true
	case `\Downarrow`:
		return "⇓", true
	case `\Updownarrow`:
		return "⇕", true
	case `\sum`:
		return "∑", true
	case `\prod`:
		return "∏", true
	case `\int`:
		return "∫", true
	case `\oint`:
		return "∮", true
	case `\iint`:
		return "∬", true
	case `\iiint`:
		return "∭", true
	case `\ldots`, `\dots`:
		return "…", true
	case `\cdots`:
		return "⋯", true
	case `\vdots`:
		return "⋮", true
	case `\ddots`:
		return "⋱", true
	case `\quad`:
		return " ", true
	case `\qquad`:
		return "  ", true
	case `\gcd`:
		return "gcd", true
	case `\log`:
		return "log", true
	case `\sin`:
		return "sin", true
	case `\cos`:
		return "cos", true
	case `\exp`:
		return "exp", true
	case `\ln`:
		return "ln", true
	case `\min`:
		return "min", true
	case `\max`:
		return "max", true
	default:
		return "", false
	}
}

func mapAccent(command string) string {
	switch command {
	case `\overline`, `\bar`:
		return "¯"
	case `\hat`:
		return "^"
	case `\vec`:
		return "→"
	case `\dot`:
		return "˙"
	case `\ddot`:
		return "¨"
	case `\check`:
		return "ˇ"
	case `\breve`:
		return "˘"
	case `\acute`:
		return "´"
	case `\grave`:
		return "`"
	default:
		return "~"
	}
}

func script(r rune) rune {
	switch r {
	case 'B':
		return 'ℬ'
	case 'E':
		return 'ℰ'
	case 'F':
		return 'ℱ'
	case 'H':
		return 'ℋ'
	case 'I':
		return 'ℐ'
	case 'L':
		return 'ℒ'
	case 'M':
		return 'ℳ'
	case 'R':
		return 'ℛ'
	case 'e':
		return 'ℯ'
	case 'g':
		return 'ℊ'
	case 'o':
		return 'ℴ'
	}
	switch {
	case r >= 'A' && r <= 'Z':
		return 0x1D49C + (r - 'A')
	case r >= 'a' && r <= 'z':
		return 0x1D4B6 + (r - 'a')
	default:
		return r
	}
}

func bold(r rune) rune {
	switch {
	case r >= 'A' && r <= 'Z':
		return 0x1D400 + (r - 'A')
	case r >= 'a' && r <= 'z':
		return 0x1D41A + (r - 'a')
	case r >= '0' && r <= '9':
		return 0x1D7CE + (r - '0')
	default:
		return r
	}
}

func italic(r rune) rune {
	switch {
	case r == 'h':
		return 'ℎ'
	case r >= 'A' && r <= 'Z':
		return 0x1D434 + (r - 'A')
	case r >= 'a' && r <= 'z':
		return 0x1D44E + (r - 'a')
	default:
		return r
	}
}

func fraktur(r rune) rune {
	switch {
	case r >= 'A' && r <= 'Z':
		switch r {
		case 'C':
			return 'ℭ'
		case 'H':
			return 'ℌ'
		case 'I':
			return 'ℑ'
		case 'R':
			return 'ℜ'
		case 'Z':
			return 'ℨ'
		}
		return 0x1D504 + (r - 'A')
	case r >= 'a' && r <= 'z':
		return 0x1D51E + (r - 'a')
	default:
		return r
	}
}

func sansSerif(r rune) rune {
	switch {
	case r >= 'A' && r <= 'Z':
		return 0x1D5A0 + (r - 'A')
	case r >= 'a' && r <= 'z':
		return 0x1D5BA + (r - 'a')
	case r >= '0' && r <= '9':
		return 0x1D7E2 + (r - '0')
	default:
		return r
	}
}

func doubleStruck(r rune) rune {
	switch {
	case r >= 'A' && r <= 'Z':
		switch r {
		case 'C':
			return 'ℂ'
		case 'H':
			return 'ℍ'
		case 'N':
			return 'ℕ'
		case 'P':
			return 'ℙ'
		case 'Q':
			return 'ℚ'
		case 'R':
			return 'ℝ'
		case 'Z':
			return 'ℤ'
		}
		return 0x1D538 + (r - 'A')
	case r >= 'a' && r <= 'z':
		return 0x1D552 + (r - 'a')
	case r >= '0' && r <= '9':
		return 0x1D7D8 + (r - '0')
	default:
		return r
	}
}

func monospace(r rune) rune {
	switch {
	case r >= 'A' && r <= 'Z':
		return 0x1D670 + (r - 'A')
	case r >= 'a' && r <= 'z':
		return 0x1D68A + (r - 'a')
	case r >= '0' && r <= '9':
		return 0x1D7F6 + (r - '0')
	default:
		return r
	}
}

// boldItalic follows \boldsymbol: Latin and lowercase
// Greek letters are bold italic, while digits and
// uppercase Greek are bold upright.
func boldItalic(r rune) rune {
	switch r {
	case 'ϵ':
		return 0x1D750
	case 'ϑ':
		return 0x1D751
	case 'ϰ':
		return 0x1D752
	case 'ϕ':
		return 0x1D753
	case 'ϱ':
		return 0x1D754
	case 'ϖ':
		return 0x1D755
	}
	switch {
	case r >= 'A' && r <= 'Z':
		return 0x1D468 + (r - 'A')
	case r >= 'a' && r <= 'z':
		return 0x1D482 + (r - 'a')
	case r >= '0' && r <= '9':
		return 0x1D7CE + (r - '0')
	case r >= 'Α' && r <= 'Ω':
		return 0x1D6A8 + (r - 'Α')
	case r >= 'α' && r <= 'ω':
		return 0x1D736 + (r - 'α')
	default:
		return r
	}
}

func splitOnAmpersand(nodes []latex.Node) [][]latex.Node {
	var columns [][]latex.Node
	var current []latex.Node
	for _, node := range nodes {
		if operator, ok := node.(latex.Operator); ok && string(operator) == "&" {
			columns = append(columns, current)
			current = nil
			continue
		}
		current = append(current, node)
	}
	return append(columns, current)
}

func splitOnLineBreak(nodes []latex.Node) [][]latex.Node {
	var rows [][]latex.Node
	var current []latex.Node
	for _, node := range nodes {
		if operator, ok := node.(latex.Operator); ok && string(operator) == `\\` {
			rows = append(rows, current)
			current = nil
			continue
		}
		if _, ok := node.(latex.Space); ok && len(current) == 0 {
			continue
		}
		current = append(current, node)
	}
	if len(current) > 0 {
		rows = append(rows, current)
	}
	return rows
}
