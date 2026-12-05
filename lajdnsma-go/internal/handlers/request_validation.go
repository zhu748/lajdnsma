package handlers

import (
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"

	"lajdnsma-go/internal/core"
)

type requestField struct {
	name    string
	kind    string
	nonNull bool
}

var openAIFields = []requestField{
	{"model", "string", true}, {"messages", "objects", true},
	{"temperature", "float", true}, {"top_p", "float", false}, {"top_k", "float", false},
	{"n", "int", true}, {"stream", "bool", true}, {"stop", "stop", false},
	{"max_tokens", "positive-int", false}, {"response_format", "dict", false},
	{"presence_penalty", "float", false}, {"frequency_penalty", "float", false},
	{"seed", "int", false}, {"logprobs", "bool", false}, {"response_logprobs", "bool", false},
	{"thinking_budget", "int", false}, {"enable_thinking", "bool", false},
	{"reasoning_effort", "string", false}, {"expose_reasoning", "bool", false},
	{"source_protocol", "string", false}, {"tools", "objects", false},
	{"tool_choice", "tool-choice", false}, {"parallel_tool_calls", "bool", false},
}

// parseOpenAIRequest restores the Python request schema's coercion and reports
// malformed fields before decoding into the internal Go type.
func parseOpenAIRequest(payload map[string]any) (*core.Request, error) {
	return parseChatFields(payload, openAIFields)
}

var standaloneVertexFields = []requestField{
	{"model", "string", true}, {"messages", "vertex-messages", true},
	{"temperature", "float", false}, {"max_tokens", "int", false},
	{"top_p", "float", false}, {"top_k", "int", false}, {"stream", "bool", false},
	{"stop", "strings", false}, {"presence_penalty", "float", false}, {"frequency_penalty", "float", false},
	{"seed", "int", false}, {"logprobs", "bool", false}, {"response_logprobs", "bool", false}, {"n", "int", false},
	{"response_format", "dict", false}, {"thinking_budget", "int", false}, {"enable_thinking", "bool", false},
	{"reasoning_effort", "string", false}, {"expose_reasoning", "bool", false}, {"source_protocol", "string", false},
	{"tools", "objects", false}, {"tool_choice", "tool-choice", false}, {"parallel_tool_calls", "bool", false},
}

func parseStandaloneVertexRequest(payload map[string]any) (*core.Request, error) {
	req, err := parseChatFields(payload, standaloneVertexFields)
	if err != nil {
		return nil, err
	}
	defaultValue := 1.0
	if _, present := payload["temperature"]; !present {
		req.OpenAI.Temperature = &defaultValue
	}
	if _, present := payload["top_p"]; !present {
		req.OpenAI.TopP = &defaultValue
	}
	return req, nil
}

func parseChatFields(payload map[string]any, fields []requestField) (*core.Request, error) {
	normalized := make(map[string]any, len(fields))
	var errs ValidationErrors
	for _, field := range fields {
		name := field.name
		if name == "max_tokens" {
			if _, present := payload["max_completion_tokens"]; present {
				name = "max_completion_tokens"
			}
		}
		value, present := payload[name]
		loc := []any{"body", name}
		if !present {
			if name == "model" || name == "messages" {
				errs.add(loc, "missing", "Field required", payload)
			}
			continue
		}
		if value == nil && !field.nonNull {
			normalized[field.name] = nil
			continue
		}
		normalized[field.name] = errs.field(loc, field.kind, value)
	}
	if len(errs.Detail) != 0 {
		return nil, &errs
	}

	raw, err := json.Marshal(normalized)
	if err != nil {
		return nil, err
	}
	var request core.ChatCompletionRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		return nil, err
	}
	return core.NewOpenAIRequest(&request), nil
}

type geminiField struct {
	name, alternate, kind string
}

var geminiBodyFields = []geminiField{
	{"contents", "", "objects"},
	{"systemInstruction", "system_instruction", "dict"},
	{"safetySettings", "", "objects"},
	{"generationConfig", "", "dict"},
	{"tools", "", "objects"},
	{"toolConfig", "tool_config", "dict"},
}

func geminiBodyField(payload map[string]any, field geminiField) (name string, value any, present bool) {
	name = field.name
	value, present = payload[name]
	if !present && field.alternate != "" {
		name = field.alternate
		value, present = payload[name]
	}
	return name, value, present
}

func validateGeminiPayload(payload map[string]any, prefix []any) []map[string]any {
	var errs ValidationErrors
	for _, field := range geminiBodyFields {
		name, value, present := geminiBodyField(payload, field)
		if name == "contents" && !present {
			errs.add(append(prefix, name), "missing", "Field required", payload)
		} else if present && (name == "contents" || value != nil) {
			errs.field(append(prefix, name), field.kind, value)
		}
	}
	return errs.Detail
}

func (e *ValidationErrors) add(loc []any, kind, message string, input any) {
	e.Detail = append(e.Detail, map[string]any{
		"type": kind, "loc": slices.Clone(loc), "msg": message, "input": input,
	})
}

func (e *ValidationErrors) field(loc []any, kind string, input any) any {
	switch kind {
	case "string":
		if _, ok := input.(string); !ok {
			e.add(loc, "string_type", "Input should be a valid string", input)
		}
	case "dict":
		if _, ok := input.(map[string]any); !ok {
			e.add(loc, "dict_type", "Input should be a valid dictionary", input)
		}
	case "objects", "strings", "vertex-messages":
		list, ok := input.([]any)
		if !ok {
			e.add(loc, "list_type", "Input should be a valid list", input)
			break
		}
		itemKind := "dict"
		if kind == "strings" {
			itemKind = "string"
		} else if kind == "vertex-messages" {
			itemKind = "vertex-message"
		}
		for i, item := range list {
			e.field(append(loc, i), itemKind, item)
		}
	case "vertex-message":
		message, ok := input.(map[string]any)
		if !ok {
			e.add(loc, "model_attributes_type", "Input should be a valid dictionary or object to extract fields from", input)
			break
		}
		if role, exists := message["role"]; exists {
			e.field(append(loc, "role"), "string", role)
		} else {
			e.add(append(loc, "role"), "missing", "Field required", message)
		}
		if content := message["content"]; content != nil {
			if _, text := content.(string); !text {
				e.validateVertexContent(append(loc, "content"), content)
			}
		}
	case "float", "int", "positive-int":
		return e.numberField(loc, kind, input)
	case "bool":
		if value, ok := requestBool(input); ok {
			return value
		}
		switch input.(type) {
		case string, float64, json.Number, PyFloat, PyInt:
			e.add(loc, "bool_parsing", "Input should be a valid boolean, unable to interpret input", input)
		default:
			e.add(loc, "bool_type", "Input should be a valid boolean", input)
		}
	case "stop":
		if _, ok := input.(string); ok {
			break
		}
		list, isList := input.([]any)
		if isList && !slices.ContainsFunc(list, func(item any) bool { _, ok := item.(string); return !ok }) {
			break
		}
		e.field(append(loc, "str"), "string", input)
		if isList {
			for i, item := range list {
				e.field(append(loc, "list[str]", i), "string", item)
			}
		} else {
			e.add(append(loc, "list[str]"), "list_type", "Input should be a valid list", input)
		}
	case "tool-choice":
		switch input {
		case "auto", "none", "required":
			return input
		}
		if _, ok := input.(map[string]any); !ok {
			e.add(append(loc, "literal['none','auto','required']"), "literal_error", "Input should be 'none', 'auto' or 'required'", input)
			e.Detail[len(e.Detail)-1]["ctx"] = map[string]any{"expected": "'none', 'auto' or 'required'"}
			e.field(append(loc, "dict[str,any]"), "dict", input)
		}
	}
	return input
}

func (e *ValidationErrors) validateVertexContent(loc []any, input any) {
	list, isList := input.([]any)
	const listName = "list[union[ContentPartText,ContentPartImage,dict[str,any]]]"
	if !isList {
		e.field(append(loc, "str"), "string", input)
		e.add(append(loc, listName), "list_type", "Input should be a valid list", input)
		return
	}
	stringErrorAdded := false
	for i, item := range list {
		if _, ok := item.(map[string]any); ok {
			continue
		}
		if !stringErrorAdded {
			e.field(append(loc, "str"), "string", input)
			stringErrorAdded = true
		}
		itemLoc := append(loc, listName, i)
		for _, model := range []string{"ContentPartText", "ContentPartImage"} {
			e.add(append(itemLoc, model), "model_attributes_type", "Input should be a valid dictionary or object to extract fields from", item)
		}
		e.field(append(itemLoc, "dict[str,any]"), "dict", item)
	}
}

func requestBool(input any) (bool, bool) {
	switch value := input.(type) {
	case bool:
		return value, true
	case float64:
		return value == 1, value == 0 || value == 1
	case string:
		switch strings.ToLower(value) {
		case "1", "on", "t", "true", "y", "yes":
			return true, true
		case "0", "off", "f", "false", "n", "no":
			return false, true
		}
	}
	return false, false
}

func (e *ValidationErrors) numberField(loc []any, kind string, input any) any {
	expected := "an integer"
	label := "a valid integer"
	if kind == "float" {
		expected = "a number"
		label = "a valid number"
	}
	message := "Input should be " + label
	errKind := "int"
	if kind == "float" {
		errKind = "float"
	}
	var value float64
	switch v := input.(type) {
	case float64:
		value = v
	case PyFloat:
		value = v.Value
	case json.Number:
		if kind != "float" {
			n, err := strconv.ParseInt(v.String(), 10, strconv.IntSize)
			if err != nil {
				e.add(loc, "int_parsing_size", "Unable to parse input string as an integer, exceeded maximum size", input)
				return nil
			}
			return e.checkedInt(loc, kind, input, int(n))
		}
		value, _ = v.Float64()
	case PyInt:
		return e.numberField(loc, kind, json.Number(v.Raw))
	case bool:
		if v {
			value = 1
		}
	case string:
		if text, ok := decimalString(v); ok {
			if kind == "float" {
				if n, err := strconv.ParseFloat(text, 64); err == nil {
					return n
				}
			} else {
				integer := strings.TrimRight(text, "0")
				if strings.HasSuffix(integer, ".") {
					text = strings.TrimSuffix(integer, ".")
				}
				if n, err := strconv.ParseInt(text, 10, strconv.IntSize); err == nil {
					return e.checkedInt(loc, kind, input, int(n))
				}
			}
		}
		e.add(loc, errKind+"_parsing", message+", unable to parse string as "+expected, input)
		return nil
	default:
		e.add(loc, errKind+"_type", message, input)
		return nil
	}
	if kind == "float" {
		return value
	}
	bound := math.Ldexp(1, strconv.IntSize-1)
	if value < -bound || value >= bound || math.IsInf(value, 0) || math.IsNaN(value) {
		e.add(loc, "int_parsing_size", "Unable to parse input string as an integer, exceeded maximum size", input)
		return nil
	}
	if value != math.Trunc(value) {
		e.add(loc, "int_from_float", message+", got a number with a fractional part", input)
		return nil
	}
	return e.checkedInt(loc, kind, input, int(value))
}

func decimalString(value string) (string, bool) {
	text := strings.TrimSpace(value)
	if strings.ContainsAny(text, "xX") {
		return "", false
	}
	for i := 0; i < len(text); i++ {
		if text[i] == '_' && (i == 0 || i+1 == len(text) ||
			text[i-1] < '0' || text[i-1] > '9' || text[i+1] < '0' || text[i+1] > '9') {
			return "", false
		}
	}
	return strings.ReplaceAll(text, "_", ""), true
}

func (e *ValidationErrors) checkedInt(loc []any, kind string, input any, value int) int {
	if kind == "positive-int" && value <= 0 {
		e.add(loc, "greater_than", "Input should be greater than 0", input)
		e.Detail[len(e.Detail)-1]["ctx"] = map[string]any{"gt": 0}
	}
	return value
}
