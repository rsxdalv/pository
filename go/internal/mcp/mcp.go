// Package mcp is the Go form of mcp-action-workflow/src/index.ts: a stdio MCP
// server with two tools. It answers as @modelcontextprotocol/sdk 1.25 does,
// without depending on an SDK.
package mcp

import (
	"bufio"
	"io"
	"math"
	"strings"

	"github.com/rsxdalv/pository/go/internal/js"
)

var protocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05", "2024-10-07"}

type tool struct {
	name, description string
	fields            []string
	run               func(map[string]string) string
}

var tools = []tool{
	{
		name:        "generate_github_workflow",
		description: "Generate a GitHub Actions workflow that uses ./action.yml to push a Debian package to Pository.",
		fields:      []string{"workflowName", "workflowFile", "actionPath", "packagePath", "repo", "distribution", "component", "hostSecret", "apiKeySecret"},
		run:         workflow,
	},
	{
		name:        "gh_secret_commands",
		description: "Print gh CLI commands to set Pository secrets for the workflow.",
		fields:      []string{"hostSecret", "apiKeySecret", "deployWebhookSecret", "env", "org"},
		run:         secretCommands,
	},
}

func or(v, def string) string {
	if v = js.Trim(v); v != "" {
		return v
	}
	return def
}

func workflow(in map[string]string) string {
	file := or(in["workflowFile"], ".github/workflows/push-to-pository.yml")
	yaml := `name: ` + or(in["workflowName"], "Upload Debian package to Pository") + `

on:
  workflow_dispatch:
    inputs:
      package_path:
        description: Debian package path (glob or file)
        required: true
        default: ` + or(in["packagePath"], "dist/*.deb") + `

jobs:
  upload:
    runs-on: ubuntu-latest
    steps:
      - name: Checkout
        uses: actions/checkout@v4

      - name: Upload package to Pository
        uses: ` + or(in["actionPath"], "./") + `
        with:
          host: ${{ secrets.` + or(in["hostSecret"], "POSITORY_URL") + ` }}
          api-key: ${{ secrets.` + or(in["apiKeySecret"], "POSITORY_API_KEY") + ` }}
          file: ${{ inputs.package_path }}
          repo: ` + or(in["repo"], "default") + `
          distribution: ` + or(in["distribution"], "stable") + `
          component: ` + or(in["component"], "main") + `
`
	return "Add to " + file + ":\n\n" + js.Trim(yaml)
}

func secretCommands(in map[string]string) string {
	env, org := js.Trim(in["env"]), js.Trim(in["org"])
	scope, details := "", "Targets repository secrets"
	if env != "" {
		scope, details = " --env "+env, "Targets environment: "+env
	} else if org != "" {
		scope, details = " --org "+org, "Targets organization: "+org
	}
	lines := []string{details}
	for _, s := range [][2]string{
		{or(in["hostSecret"], "POSITORY_URL"), "https://pository.example.com"},
		{or(in["apiKeySecret"], "POSITORY_API_KEY"), "<api-key-with-write-access>"},
		{or(in["deployWebhookSecret"], "DEPLOY_WEBHOOK_URL"), "https://ansible.example.com"},
	} {
		// String.replace substitutes "$&" and friends in the replacement.
		prefix := replaceOnce("gh secret set <SECRET_NAME>"+scope, "<SECRET_NAME>", s[0])
		lines = append(lines, prefix+` --body "`+s[1]+`"`)
	}
	return strings.Join(lines, "\n")
}

// replaceOnce is String.prototype.replace with a string pattern, including the
// "$" sequences JavaScript expands in the replacement.
func replaceOnce(s, pattern, with string) string {
	i := strings.Index(s, pattern)
	if i < 0 {
		return s
	}
	expanded := strings.NewReplacer("$$", "$", "$&", pattern, "$`", s[:i], "$'", s[i+len(pattern):]).Replace(with)
	return s[:i] + expanded + s[i+len(pattern):]
}

func typeName(v any, present bool) string {
	if !present {
		return "undefined"
	}
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case float64:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	}
	return "object"
}

// issues renders validation failures the way JSON.stringify prints zod's.
func issues(list []any) string { return string(js.Indented(list)) }

// protocolIssue is the zod 4 shape used for protocol messages.
func protocolIssue(expected string, got any, present bool, path ...any) any {
	return js.New("expected", expected, "code", "invalid_type", "path", path,
		"message", "Invalid input: expected "+expected+", received "+typeName(got, present))
}

// argumentIssue is the zod 3 shape used for tool arguments.
func argumentIssue(expected, received, message string, path []any) any {
	return js.New("code", "invalid_type", "expected", expected, "received", received, "path", path, "message", message)
}

type rpcError struct {
	code    int
	message string
}

func check(list []any) *rpcError {
	if len(list) == 0 {
		return nil
	}
	return &rpcError{-32603, issues(list)}
}

func require(list *[]any, o *js.Object, key, expected string, path ...any) {
	v, ok := o.Get(key)
	if !ok || typeName(v, ok) != expected {
		*list = append(*list, protocolIssue(expected, v, ok, path...))
	}
}

func handle(method string, params *js.Object, hasParams bool) (any, *rpcError) {
	switch method {
	case "ping":
		return js.New(), nil
	case "initialize":
		if !hasParams {
			return nil, check([]any{protocolIssue("object", nil, false, "params")})
		}
		var bad []any
		require(&bad, params, "protocolVersion", "string", "params", "protocolVersion")
		require(&bad, params, "capabilities", "object", "params", "capabilities")
		require(&bad, params, "clientInfo", "object", "params", "clientInfo")
		if info, ok := params.Val("clientInfo").(*js.Object); ok {
			require(&bad, info, "name", "string", "params", "clientInfo", "name")
			require(&bad, info, "version", "string", "params", "clientInfo", "version")
		}
		if err := check(bad); err != nil {
			return nil, err
		}
		version := protocolVersions[0]
		for _, v := range protocolVersions {
			if params.Val("protocolVersion") == any(v) {
				version = v
			}
		}
		return js.New(
			"protocolVersion", version,
			"capabilities", js.New("tools", js.New("listChanged", true)),
			"serverInfo", js.New("name", "pository-action-mcp", "version", "0.1.0"),
		), nil
	case "tools/list":
		if v, ok := params.Get("cursor"); ok {
			if _, isString := v.(string); !isString {
				return nil, check([]any{protocolIssue("string", v, true, "params", "cursor")})
			}
		}
		return js.New("tools", toolList()), nil
	case "tools/call":
		return callTool(params, hasParams)
	}
	return nil, &rpcError{-32601, "Method not found"}
}

func toolList() []any {
	var out []any
	for _, t := range tools {
		properties := js.New()
		for _, f := range t.fields {
			properties.Set(f, js.New("type", "string"))
		}
		out = append(out, js.New(
			"name", t.name,
			"description", t.description,
			"inputSchema", js.New("type", "object", "properties", properties, "additionalProperties", false,
				"$schema", "http://json-schema.org/draft-07/schema#"),
			"execution", js.New("taskSupport", "forbidden"),
		))
	}
	return out
}

func text(s string, isError bool) *js.Object {
	out := js.New("content", []any{js.New("type", "text", "text", s)})
	if isError {
		out.Set("isError", true)
	}
	return out
}

// jsProperties are names the SDK finds on every plain object.
var jsProperties = map[string]bool{
	"constructor": true, "__defineGetter__": true, "__defineSetter__": true, "hasOwnProperty": true,
	"__lookupGetter__": true, "__lookupSetter__": true, "isPrototypeOf": true, "propertyIsEnumerable": true,
	"toString": true, "valueOf": true, "__proto__": true, "toLocaleString": true,
}

func callTool(params *js.Object, hasParams bool) (any, *rpcError) {
	if !hasParams {
		return nil, check([]any{protocolIssue("object", nil, false, "params")})
	}
	var bad []any
	require(&bad, params, "name", "string", "params", "name")
	args, hasArgs := params.Get("arguments")
	object, isObject := args.(*js.Object)
	if hasArgs && !isObject {
		bad = append(bad, protocolIssue("record", args, true, "params", "arguments"))
	}
	if err := check(bad); err != nil {
		return nil, err
	}
	name := params.Str("name")
	for _, t := range tools {
		if t.name != name {
			continue
		}
		invalid := func(list []any) (any, *rpcError) {
			return text("MCP error -32602: Input validation error: Invalid arguments for tool "+name+": "+issues(list), true), nil
		}
		// Calling without arguments fails, as it does in the TypeScript.
		if !hasArgs {
			return invalid([]any{argumentIssue("object", "undefined", "Required", []any{})})
		}
		in := map[string]string{}
		var wrong []any
		for _, f := range t.fields {
			v, ok := object.Get(f)
			if !ok {
				continue
			}
			s, isString := v.(string)
			if !isString {
				received := typeName(v, true)
				wrong = append(wrong, argumentIssue("string", received, "Expected string, received "+received, []any{f}))
			}
			in[f] = s
		}
		if len(wrong) > 0 {
			return invalid(wrong)
		}
		return text(t.run(in), false), nil
	}
	if jsProperties[name] {
		return text("MCP error -32602: Tool "+name+" disabled", true), nil
	}
	return text("MCP error -32602: Tool "+name+" not found", true), nil
}

// reply handles one line; nil means nothing is sent (notifications, responses
// and malformed messages are ignored).
func reply(line []byte) []byte {
	v, err := js.Parse(line)
	if err != nil {
		return nil
	}
	msg, ok := v.(*js.Object)
	if !ok || msg.Val("jsonrpc") != any("2.0") {
		return nil
	}
	method, ok := msg.Val("method").(string)
	if !ok {
		return nil
	}
	id, hasID := msg.Get("id")
	if !hasID {
		return nil
	}
	switch x := id.(type) {
	case string:
	case float64:
		if x != math.Trunc(x) {
			return nil
		}
	default:
		return nil
	}
	for _, k := range msg.Keys() {
		if k != "jsonrpc" && k != "id" && k != "method" && k != "params" {
			return nil
		}
	}
	raw, hasParams := msg.Get("params")
	params, isObject := raw.(*js.Object)
	if hasParams && !isObject {
		return nil
	}
	result, rpcErr := handle(method, params, hasParams)
	var out *js.Object
	if rpcErr != nil {
		out = js.New("jsonrpc", "2.0", "id", id, "error", js.New("code", rpcErr.code, "message", rpcErr.message))
	} else {
		out = js.New("result", result, "jsonrpc", "2.0", "id", id)
	}
	return append(js.Stringify(out), '\n')
}

// Serve reads newline-delimited messages until in is closed.
func Serve(in io.Reader, out io.Writer) error {
	r := bufio.NewReader(in)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			if err == io.EOF {
				return nil // an unterminated message is never delivered
			}
			return err
		}
		if res := reply(line); res != nil {
			if _, err := out.Write(res); err != nil {
				return err
			}
		}
	}
}
