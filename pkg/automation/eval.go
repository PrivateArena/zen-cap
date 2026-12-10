package automation

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var varRegex = regexp.MustCompile(`\$\{([a-zA-Z0-9_.]+)\}`)

// Interpolate substitutes ${var_name} placeholders in a string with values from the vars map.
func Interpolate(str string, vars map[string]interface{}) string {
	if str == "" {
		return ""
	}
	return varRegex.ReplaceAllStringFunc(str, func(match string) string {
		name := match[2 : len(match)-1]
		val, exists := lookupVar(name, vars)
		if !exists {
			return match
		}
		return fmt.Sprintf("%v", val)
	})
}

// lookupVar traverses a dotted path (e.g. "a.b.c") to find a value in a nested map.
func lookupVar(path string, vars map[string]interface{}) (interface{}, bool) {
	parts := strings.Split(path, ".")
	var current interface{} = vars
	for _, part := range parts {
		m, ok := current.(map[string]interface{})
		if !ok {
			return nil, false
		}
		val, exists := m[part]
		if !exists {
			return nil, false
		}
		current = val
	}
	return current, true
}

// evaluateValue parses and resolves basic math and type conversions for assigned values.
func evaluateValue(val interface{}, vars map[string]interface{}) interface{} {
	s, ok := val.(string)
	if !ok {
		return val
	}
	interpolated := Interpolate(s, vars)
	interpolated = strings.TrimSpace(interpolated)

	// Basic binary math operations: +, -, *, /
	operators := []string{"+", "-", "*", "/"}
	for _, op := range operators {
		idx := strings.Index(interpolated, op)
		if idx != -1 {
			leftStr := strings.TrimSpace(interpolated[:idx])
			rightStr := strings.TrimSpace(interpolated[idx+len(op):])

			var left, right float64
			if _, err1 := fmt.Sscan(leftStr, &left); err1 == nil {
				if _, err2 := fmt.Sscan(rightStr, &right); err2 == nil {
					switch op {
					case "+":
						return left + right
					case "-":
						return left - right
					case "*":
						return left * right
					case "/":
						if right != 0 {
							return left / right
						}
					}
				}
			}
		}
	}

	// Type parsing
	var floatVal float64
	if _, err := fmt.Sscan(interpolated, &floatVal); err == nil {
		return floatVal
	}
	if interpolated == "true" {
		return true
	}
	if interpolated == "false" {
		return false
	}
	return interpolated
}

// evaluateCondition evaluates a comparison string (e.g., "${counter} < 5") to a boolean value.
func evaluateCondition(cond string, vars map[string]interface{}) (bool, error) {
	if cond == "" {
		return true, nil
	}
	interpolated := Interpolate(cond, vars)
	interpolated = strings.TrimSpace(interpolated)

	operators := []string{"<=", ">=", "==", "!=", "<", ">"}
	for _, op := range operators {
		idx := strings.Index(interpolated, op)
		if idx != -1 {
			leftStr := strings.TrimSpace(interpolated[:idx])
			rightStr := strings.TrimSpace(interpolated[idx+len(op):])

			// Try numeric comparison
			var leftNum, rightNum float64
			_, errL := fmt.Sscan(leftStr, &leftNum)
			_, errR := fmt.Sscan(rightStr, &rightNum)
			if errL == nil && errR == nil {
				switch op {
				case "<":
					return leftNum < rightNum, nil
				case ">":
					return leftNum > rightNum, nil
				case "<=":
					return leftNum <= rightNum, nil
				case ">=":
					return leftNum >= rightNum, nil
				case "==":
					return leftNum == rightNum, nil
				case "!=":
					return leftNum != rightNum, nil
				}
			}

			// Try boolean comparison
			if (leftStr == "true" || leftStr == "false") && (rightStr == "true" || rightStr == "false") {
				leftBool := leftStr == "true"
				rightBool := rightStr == "true"
				switch op {
				case "==":
					return leftBool == rightBool, nil
				case "!=":
					return leftBool != rightBool, nil
				}
			}

			// String comparison
			leftStr = strings.Trim(leftStr, `"'`)
			rightStr = strings.Trim(rightStr, `"'`)
			switch op {
			case "==":
				return leftStr == rightStr, nil
			case "!=":
				return leftStr != rightStr, nil
			}
		}
	}

	if interpolated == "true" {
		return true, nil
	}
	if interpolated == "false" {
		return false, nil
	}
	return false, fmt.Errorf("invalid condition expression: %q", cond)
}

// InterpolateStep substitutes placeholders in all compatible string fields of a Step.
func InterpolateStep(step Step, vars map[string]interface{}) Step {
	step.Text = Interpolate(step.Text, vars)
	step.Keys = Interpolate(step.Keys, vars)
	step.Duration = Interpolate(step.Duration, vars)
	step.Image = Interpolate(step.Image, vars)
	step.Timeout = Interpolate(step.Timeout, vars)
	step.Target = Interpolate(step.Target, vars)
	step.Command = Interpolate(step.Command, vars)
	step.Message = Interpolate(step.Message, vars)
	step.Title = Interpolate(step.Title, vars)
	step.Output = Interpolate(step.Output, vars)
	step.Region = Interpolate(step.Region, vars)
	step.Language = Interpolate(step.Language, vars)
	step.Model = Interpolate(step.Model, vars)
	step.When = Interpolate(step.When, vars)
	step.Color = Interpolate(step.Color, vars)
	if step.Window != nil {
		winCopy := *step.Window
		winCopy.Title = Interpolate(winCopy.Title, vars)
		winCopy.Class = Interpolate(winCopy.Class, vars)
		step.Window = &winCopy
	}
	if s, ok := step.X.(string); ok {
		step.X = Interpolate(s, vars)
	}
	if s, ok := step.Y.(string); ok {
		step.Y = Interpolate(s, vars)
	}
	if s, ok := step.X2.(string); ok {
		step.X2 = Interpolate(s, vars)
	}
	if s, ok := step.Y2.(string); ok {
		step.Y2 = Interpolate(s, vars)
	}
	return step
}

// coordExtent is the size a percentage coordinate is measured against: the target's own
// picture, which is the same space a click is injected in (Target.ScreenSize is client
// space for a window-scoped run, screen space for a screen-scoped one, and already in
// template pixels for a scaled backend). 0,0 means "nobody told me", and resolveCoord
// refuses to guess.
func (ctx *ExecContext) coordExtent(isX bool) int {
	if ctx == nil || ctx.Target == nil {
		return 0
	}
	w, h := ctx.Target.ScreenSize()
	if isX {
		return w
	}
	return h
}

// resolveCoord turns one coordinate field into a pixel.
//
// Two forms, because a script's geometry is usually a PLACE, not a number. A plain number
// is a pixel, exactly as it always was. A string ending in "%" is a share of the frame the
// run is pointed at, so a swipe that starts "four fifths down the phone, in the lane right
// of the chat column" is `y: 80%, x: 58%` and still means that place when the mirror is
// 373 px instead of 464 — the same reason region shorthands and scale_ref exist.
//
// `${var}` is substituted first, so "5${n}%" and `${lane}%` work; the result must then look
// like a coordinate, or the step fails. A percentage that silently read as -1 (the old
// getIntField behaviour for anything it cannot parse) would move a pointer to the last
// match or off the edge, which is the kind of wrong that costs a reward claim.
func resolveCoord(ctx *ExecContext, v interface{}, isX bool, def int) (int, error) {
	if v == nil {
		return def, nil
	}
	s, isString := v.(string)
	if !isString || !strings.HasSuffix(strings.TrimSpace(Interpolate(s, ctx.vars())), "%") {
		return getIntField(v, ctx.vars(), def), nil
	}
	text := strings.TrimSpace(Interpolate(s, ctx.vars()))
	num := strings.TrimSpace(strings.TrimSuffix(text, "%"))
	pct, err := strconv.ParseFloat(num, 64)
	if err != nil {
		return def, fmt.Errorf("coordinate %q is not a pixel count or a percentage: write 320, or 58, or 58%%", text)
	}
	if pct < 0 || pct > 100 {
		return def, fmt.Errorf("coordinate %q: a percentage is between 0%% and 100%% of the frame", text)
	}
	extent := ctx.coordExtent(isX)
	if extent <= 0 {
		return def, fmt.Errorf("coordinate %q needs a target with a known size: the run has no frame to take %s%% of", text, num)
	}
	// 100% is the LAST pixel, not one past it: the extent is a count, and a coordinate
	// equal to it is outside the window (x11 says so, and a scrcpy click that lands on the
	// root window under the mirror does something nobody asked for).
	return int(math.Round(float64(extent-1) * pct / 100)), nil
}

// vars is the nil-safe accessor resolveCoord needs: a bare ExecContext in a test has no
// variable map, and Interpolate must not panic over it.
func (ctx *ExecContext) vars() map[string]interface{} {
	if ctx == nil {
		return nil
	}
	return ctx.Variables
}

// getIntField converts interface{} coordinate inputs to integers.
func getIntField(val interface{}, vars map[string]interface{}, defaultVal int) int {
	if val == nil {
		return defaultVal
	}
	if i, ok := val.(int); ok {
		return i
	}
	if f, ok := val.(float64); ok {
		return int(f)
	}
	if s, ok := val.(string); ok {
		interpolated := Interpolate(s, vars)
		var parsedVal float64
		if _, err := fmt.Sscan(interpolated, &parsedVal); err == nil {
			return int(parsedVal)
		}
	}
	return defaultVal
}
