package latex

import (
	"errors"
	"reflect"
	"testing"
)

func TestParseStructures(t *testing.T) {
	tests := []struct {
		name  string
		expr  string
		check func(Node) bool
	}{
		{name: "Fraction", expr: `\frac{a}{b}`, check: func(node Node) bool {
			command, ok := node.(Command)
			return ok && command.Name == `\frac` && len(command.Args) == 2
		}},
		{name: "UnbracedLetterFraction", expr: `\frac ca`, check: func(node Node) bool {
			command, ok := node.(Command)
			return ok && len(command.Args) == 2 &&
				len(command.Args[0]) == 1 && command.Args[0][0] == Letter("c") &&
				len(command.Args[1]) == 1 && command.Args[1][0] == Letter("a")
		}},
		{name: "UnbracedNumberFraction", expr: `\frac12`, check: func(node Node) bool {
			command, ok := node.(Command)
			return ok && len(command.Args) == 2 &&
				len(command.Args[0]) == 1 && command.Args[0][0] == Number("1") &&
				len(command.Args[1]) == 1 && command.Args[1][0] == Number("2")
		}},
		{name: "RootIndex", expr: `\sqrt[3]{x}`, check: func(node Node) bool {
			command, ok := node.(Command)
			return ok && len(command.Args) == 1 && len(command.OptArgs) == 1
		}},
		{name: "SubSup", expr: `\sum_{i=0}^n`, check: func(node Node) bool {
			_, ok := node.(SubSup)
			return ok
		}},
		{name: "Delimited", expr: `\left(\frac{a}{b}\right)`, check: func(node Node) bool {
			delimited, ok := node.(Delimited)
			return ok && delimited.Open == "(" && delimited.Close == ")"
		}},
		{name: "Environment", expr: `\begin{cases}a&b\\c&d\end{cases}`, check: func(node Node) bool {
			environment, ok := node.(Env)
			return ok && environment.Name == "cases"
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			nodes, err := Parse(test.expr)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if len(nodes) != 1 {
				t.Fatalf("node count = %d, want 1", len(nodes))
			}
			if !test.check(nodes[0]) {
				t.Errorf("node = %#v, want %s structure", nodes[0], test.name)
			}
		})
	}
}

func TestParseWidehatAndTexttt(t *testing.T) {
	for _, name := range []string{`\widehat`, `\texttt`} {
		for _, test := range []struct {
			name string
			expr string
			want []Node
		}{
			{
				name: "Braced",
				expr: name + `{xy}^2z`,
				want: []Node{
					Sup{Base: Command{Name: name, Args: [][]Node{{Letter("x"), Letter("y")}}}, Script: Number("2")},
					Letter("z"),
				},
			},
			{
				name: "Unbraced",
				expr: name + ` xy`,
				want: []Node{Command{Name: name, Args: [][]Node{{Letter("x")}}}, Letter("y")},
			},
		} {
			t.Run(name+"/"+test.name, func(t *testing.T) {
				got, err := Parse(test.expr)
				if err != nil {
					t.Fatalf("Parse: %v", err)
				}
				if !reflect.DeepEqual(got, test.want) {
					t.Errorf("got %#v, want %#v", got, test.want)
				}
			})
		}
	}
}

func TestParseUnknownCommand(t *testing.T) {
	nodes, err := Parse(`\unknown{x}`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got, want := len(nodes), 2; got != want {
		t.Fatalf("node count = %d, want %d", got, want)
	}
	command, ok := nodes[0].(Command)
	if !ok {
		t.Fatalf("node type = %T, want Command", nodes[0])
	}
	if got, want := command.Name, `\unknown`; got != want {
		t.Errorf("command name = %q, want %q", got, want)
	}
}

func TestParseRejectsMalformedInput(t *testing.T) {
	for _, expr := range []string{`\frac{x}`, `{x`, `x^`, `\left(x`, `\middle|`, `\begin{cases}x`, `\Big x`, `\Big\alpha`, `\left\alpha x\right)`, `\left(x\right\beta`, `\mathrel`, `\mathbin`, `\mathscr`, `\widetilde`, `\widehat`, `\texttt`, `\phantom`, `\mathsf`, `\big x`, `\Biggr\alpha`, `\overset{a}`, `\hphantom`, `\xrightarrow[a]`} {
		_, err := Parse(expr)
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("Parse(%q) error = %v, want ErrInvalid", expr, err)
		}
	}
}

func TestParseLimitOperators(t *testing.T) {
	for _, name := range []string{`\limsup`, `\liminf`, `\bigoplus`} {
		for _, scripts := range []string{`_n^r`, `^r_n`} {
			nodes, err := Parse(name + scripts + `x`)
			if err != nil {
				t.Fatal(err)
			}
			want := []Node{SubSup{Base: Command{Name: name}, Sub: Letter("n"), Sup: Letter("r")}, Letter("x")}
			if !reflect.DeepEqual(nodes, want) {
				t.Errorf("Parse(%q) = %#v, want %#v", name+scripts+`x`, nodes, want)
			}
		}
	}
}

func TestParseDeclarations(t *testing.T) {
	rm := func(nodes ...Node) Command { return Command{Name: `\rm`, Args: [][]Node{nodes}} }
	for _, test := range []struct {
		expr string
		want []Node
	}{
		{expr: `{\rm d}x`, want: []Node{rm(Letter("d")), Letter("x")}},
		{expr: `a\rm bc`, want: []Node{Letter("a"), rm(Letter("b"), Letter("c"))}},
		{expr: `\rm{a}b`, want: []Node{rm(Letter("a"), Letter("b"))}},
		{expr: `{\rm}`, want: []Node{Command{Name: `\rm`, Args: [][]Node{{}}}}},
		{expr: `\left(\rm a\right)b`, want: []Node{Delimited{Open: "(", Close: ")", Body: []Node{rm(Letter("a"))}}, Letter("b")}},
		{
			expr: `\begin{matrix}\rm a&b\\c\end{matrix}`,
			want: []Node{Env{Name: "matrix", Body: []Node{rm(Letter("a")), Operator("&"), Letter("b"), Operator(`\\`), Letter("c")}}},
		},
	} {
		t.Run(test.expr, func(t *testing.T) {
			got, err := Parse(test.expr)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("got %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestParseCommandVariants(t *testing.T) {
	for _, test := range []struct {
		expr string
		want []Node
	}{
		{expr: `\operatorname*{f}`, want: []Node{Command{Name: `\operatorname*`, Args: [][]Node{{Letter("f")}}}}},
		{expr: `\xrightarrow{f}`, want: []Node{Command{Name: `\xrightarrow`, Args: [][]Node{{Letter("f")}}}}},
		{
			expr: `\xleftarrow[g]{f}`,
			want: []Node{Command{Name: `\xleftarrow`, Args: [][]Node{{Letter("f")}}, OptArgs: [][]Node{{Letter("g")}}}},
		},
		{expr: `\overset{a}{=}`, want: []Node{Command{Name: `\overset`, Args: [][]Node{{Letter("a")}, {Operator("=")}}}}},
		{expr: `\Biggl(`, want: []Node{Command{Name: `\Biggl`, Args: [][]Node{{Operator("(")}}}}},
		{expr: `\big\lvert`, want: []Node{Command{Name: `\big`, Args: [][]Node{{Operator(`\lvert`)}}}}},
		{expr: `\Bigm|`, want: []Node{Command{Name: `\Bigm`, Args: [][]Node{{Operator("|")}}}}},
	} {
		t.Run(test.expr, func(t *testing.T) {
			got, err := Parse(test.expr)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("got %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestParseNestedAligned(t *testing.T) {
	nodes, err := Parse(`\begin{aligned}x&=\begin{aligned}u&v\\w&z\end{aligned}\\{a&b}&c\\\end{aligned}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []Node{Env{Name: "aligned", Body: []Node{
		Letter("x"), Operator("&"), Operator("="),
		Env{Name: "aligned", Body: []Node{Letter("u"), Operator("&"), Letter("v"), Operator(`\\`), Letter("w"), Operator("&"), Letter("z")}},
		Operator(`\\`), List{Letter("a"), Operator("&"), Letter("b")}, Operator("&"), Letter("c"), Operator(`\\`),
	}}}
	if !reflect.DeepEqual(nodes, want) {
		t.Errorf("got %#v, want %#v", nodes, want)
	}
}
