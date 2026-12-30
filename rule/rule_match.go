package rule

import (
	"github.com/CoreC-Dev/CoreC/core"
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/vm"
)

// A mismatch may skip the VM only when it also rules out evaluation
// errors. Only leading, infallible string equalities in an AND chain
// qualify. The first other operand ends the scan, even inside parentheses.
type matchGuard struct {
	driver string
	tag    string
}

func (g *matchGuard) collect(node ast.Node) bool {
	b, ok := node.(*ast.BinaryNode)
	if !ok {
		return false
	}
	switch b.Operator {
	case "&&", "and":
		return g.collect(b.Left) && g.collect(b.Right)
	case "==":
		id, ok := b.Left.(*ast.IdentifierNode)
		literal, isString := b.Right.(*ast.StringNode)
		if !ok || !isString {
			return false
		}
		switch id.Value {
		case "driver":
			g.driver = literal.Value
		case "tag":
			g.tag = literal.Value
		default:
			return false
		}
		return true
	}
	return false
}

// matchContext belongs to one call to Match. The environment is lazy,
// read-only and never passed to a provider or shared across points.
type matchContext struct {
	env map[string]any
	vm  vm.VM
}

func (c *matchContext) eval(point *core.DataPoint, node exprNode) bool {
	n, ok := node.(*exprLangNode)
	if !ok || n.exposesEnv {
		return node.eval(*point)
	}
	if n.guard.driver != "" && n.guard.driver != point.Driver || n.guard.tag != "" && n.guard.tag != point.Tag {
		return false
	}
	if c.env == nil {
		c.env = pointEnv(*point)
	}
	return n.run(&c.vm, c.env)
}
