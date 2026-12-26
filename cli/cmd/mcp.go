package cmd

import (
	"context"
	"fmt"
	"net/url"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
)

// mcpAllowWrites turns on the tools that change state. Off by default: an agent pointed
// at Vesta should be able to look at everything and change nothing until someone opts in.
var mcpAllowWrites bool

// maxLogTail caps how many log lines per pod the get_logs tool asks for. The API allows
// 5000, but that is far more than fits usefully in a model's context.
const maxLogTail = 1000

var mcpCmd = &cobra.Command{
	Use:   "mcp",
	Short: "Run an MCP server over stdio so AI assistants can inspect and operate Vesta",
	Long: `Run a Model Context Protocol server on stdin/stdout.

It exposes read-only tools by default: list projects and apps, read app config and
deployment history, diagnose unhealthy apps, read logs and metrics. Pass --allow-writes
to also expose deploy, rollback, restart and scale. Nothing ever deletes or reveals
secret values.

The server acts with the --token it is given. For an agent, prefer an API key with only
the "read" scope (add "deploy" if you pass --allow-writes): the API then enforces the
limit even if the client is misconfigured.

Register with Claude Code:
  claude mcp add vesta -- vesta mcp --api-url https://vesta.example.com --token $VESTA_TOKEN`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return newMCPServer(mcpAllowWrites).Run(cmd.Context(), &mcp.StdioTransport{})
	},
}

func init() {
	mcpCmd.Flags().BoolVar(&mcpAllowWrites, "allow-writes", false, "also expose deploy, rollback, restart and scale tools")
	rootCmd.AddCommand(mcpCmd)
}

// Tool inputs. The jsonschema tags become the descriptions the model sees.

type mcpNoInput struct{}

type mcpAppInput struct {
	AppID string `json:"appId" jsonschema:"the app's id, as returned by list_apps"`
}

type mcpListAppsInput struct {
	ProjectID string `json:"projectId,omitempty" jsonschema:"only list apps in this project; omit for all apps you can see"`
}

type mcpDiagnoseInput struct {
	AppID       string `json:"appId" jsonschema:"the app's id"`
	Environment string `json:"environment,omitempty" jsonschema:"limit to one environment, e.g. production; omit for all"`
}

type mcpLogsInput struct {
	AppID       string `json:"appId" jsonschema:"the app's id"`
	Environment string `json:"environment" jsonschema:"environment name, e.g. staging or production"`
	Tail        int    `json:"tail,omitempty" jsonschema:"lines per pod, default 200, max 1000"`
	Previous    bool   `json:"previous,omitempty" jsonschema:"logs of the previous (crashed) container instead of the current one"`
	Pod         string `json:"pod,omitempty" jsonschema:"one pod's name; omit for every pod of the app"`
}

type mcpMetricsInput struct {
	AppID       string `json:"appId" jsonschema:"the app's id"`
	Environment string `json:"environment" jsonschema:"environment name"`
}

type mcpDeployInput struct {
	AppID       string `json:"appId" jsonschema:"the app's id"`
	Environment string `json:"environment" jsonschema:"environment to deploy to"`
	Tag         string `json:"tag" jsonschema:"image tag to deploy; the repository comes from the app's config"`
	Reason      string `json:"reason,omitempty" jsonschema:"why, recorded in the deployment history"`
}

type mcpRollbackInput struct {
	AppID       string `json:"appId" jsonschema:"the app's id"`
	Environment string `json:"environment" jsonschema:"environment to roll back"`
	Version     int    `json:"version" jsonschema:"deployment version to return to, from list_deployments"`
	Reason      string `json:"reason,omitempty" jsonschema:"why, recorded in the deployment history"`
}

type mcpRestartInput struct {
	AppID       string `json:"appId" jsonschema:"the app's id"`
	Environment string `json:"environment" jsonschema:"environment whose pods to restart"`
}

type mcpScaleInput struct {
	AppID       string `json:"appId" jsonschema:"the app's id"`
	Environment string `json:"environment" jsonschema:"environment to scale"`
	Replicas    int    `json:"replicas" jsonschema:"replica count, at least 1; 0 is refused"`
}

// newMCPServer builds the server and registers its tools. Write tools are only
// registered, and so only visible to the client, when allowWrites is set.
func newMCPServer(allowWrites bool) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "vesta", Version: version}, nil)

	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true}

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_projects",
		Description: "List the Vesta projects you can access.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ mcpNoInput) (*mcp.CallToolResult, any, error) {
		return mcpGet("/api/v1/projects", nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_apps",
		Description: "List apps, optionally only those in one project.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpListAppsInput) (*mcp.CallToolResult, any, error) {
		if in.ProjectID != "" {
			return mcpGet("/api/v1/projects/"+url.PathEscape(in.ProjectID)+"/apps", nil)
		}
		return mcpGet("/api/v1/apps", nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_app",
		Description: "Get an app's configuration and status: image, environments, replicas, resources, ingress, health checks.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpAppInput) (*mcp.CallToolResult, any, error) {
		if err := requireFields(map[string]string{"appId": in.AppID}); err != nil {
			return nil, nil, err
		}
		return mcpGet(appPath(in.AppID, ""), nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_deployments",
		Description: "List an app's deployment history, newest versions included, with version numbers usable for rollback.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpAppInput) (*mcp.CallToolResult, any, error) {
		if err := requireFields(map[string]string{"appId": in.AppID}); err != nil {
			return nil, nil, err
		}
		return mcpGet(appPath(in.AppID, "/deployments"), nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "diagnose_app",
		Description: "Explain why an app is unhealthy: per-environment pod states, recent Kubernetes events and " +
			"a plain-language hint for each known failure reason. Start here when something is broken.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpDiagnoseInput) (*mcp.CallToolResult, any, error) {
		if err := requireFields(map[string]string{"appId": in.AppID}); err != nil {
			return nil, nil, err
		}
		q := url.Values{}
		if in.Environment != "" {
			q.Set("environment", in.Environment)
		}
		return mcpGet(appPath(in.AppID, "/diagnostics"), q)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_logs",
		Description: "Get recent log lines from an app's pods in one environment. Set previous=true to read why a crashed container died.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpLogsInput) (*mcp.CallToolResult, any, error) {
		if err := requireFields(map[string]string{"appId": in.AppID, "environment": in.Environment}); err != nil {
			return nil, nil, err
		}
		tail := in.Tail
		if tail <= 0 {
			tail = 200
		}
		if tail > maxLogTail {
			tail = maxLogTail
		}
		q := url.Values{"environment": {in.Environment}, "tail": {strconv.Itoa(tail)}}
		if in.Previous {
			q.Set("previous", "true")
		}
		if in.Pod != "" {
			q.Set("pod", in.Pod)
		}
		return mcpGet(appPath(in.AppID, "/logs"), q)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_metrics",
		Description: "Get an app's pods in one environment with their status, restarts and resource usage.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpMetricsInput) (*mcp.CallToolResult, any, error) {
		if err := requireFields(map[string]string{"appId": in.AppID, "environment": in.Environment}); err != nil {
			return nil, nil, err
		}
		return mcpGet(appPath(in.AppID, "/metrics"), url.Values{"environment": {in.Environment}})
	})

	if allowWrites {
		registerMCPWriteTools(s)
	}
	return s
}

func registerMCPWriteTools(s *mcp.Server) {
	notDestructive := false
	write := &mcp.ToolAnnotations{DestructiveHint: &notDestructive}

	mcp.AddTool(s, &mcp.Tool{
		Name:        "deploy",
		Description: "Deploy a new image tag of an app to one environment.",
		Annotations: write,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpDeployInput) (*mcp.CallToolResult, any, error) {
		if err := requireFields(map[string]string{"appId": in.AppID, "environment": in.Environment, "tag": in.Tag}); err != nil {
			return nil, nil, err
		}
		return mcpSend("POST", appPath(in.AppID, "/deploy"), map[string]any{
			"environment": in.Environment, "tag": in.Tag, "type": "image", "reason": in.Reason,
		})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "rollback",
		Description: "Roll an app in one environment back to an earlier deployment version (see list_deployments).",
		Annotations: write,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpRollbackInput) (*mcp.CallToolResult, any, error) {
		if err := requireFields(map[string]string{"appId": in.AppID, "environment": in.Environment}); err != nil {
			return nil, nil, err
		}
		if in.Version < 1 {
			return nil, nil, fmt.Errorf("version must be a deployment version number from list_deployments")
		}
		return mcpSend("POST", appPath(in.AppID, "/rollback"), map[string]any{
			"environment": in.Environment, "version": in.Version, "reason": in.Reason,
		})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "restart",
		Description: "Restart an app's pods in one environment without redeploying.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &notDestructive, IdempotentHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpRestartInput) (*mcp.CallToolResult, any, error) {
		if err := requireFields(map[string]string{"appId": in.AppID, "environment": in.Environment}); err != nil {
			return nil, nil, err
		}
		return mcpSend("POST", appPath(in.AppID, "/restart"), map[string]any{"environment": in.Environment})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "scale",
		Description: "Set how many replicas an app runs in one environment. Refused where autoscaling is on.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &notDestructive, IdempotentHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpScaleInput) (*mcp.CallToolResult, any, error) {
		if err := requireFields(map[string]string{"appId": in.AppID, "environment": in.Environment}); err != nil {
			return nil, nil, err
		}
		// The API accepts 0, which takes the app offline. A model leaving the field out
		// also arrives here as 0, so that is not something to do on its say-so.
		if in.Replicas < 1 {
			return nil, nil, fmt.Errorf("replicas must be at least 1")
		}
		return mcpSend("POST", appPath(in.AppID, "/scale"), map[string]any{"environment": in.Environment, "replicas": in.Replicas})
	})
}

func appPath(appID, suffix string) string {
	return "/api/v1/apps/" + url.PathEscape(appID) + suffix
}

func requireFields(fields map[string]string) error {
	for name, value := range fields {
		if value == "" {
			return fmt.Errorf("%s is required", name)
		}
	}
	return nil
}

// mcpGet and mcpSend pass the API's JSON through as the tool result. An error from the
// API comes back as a tool error, so the model sees the server's message.
func mcpGet(path string, query url.Values) (*mcp.CallToolResult, any, error) {
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return mcpSend("GET", path, nil)
}

func mcpSend(method, path string, body any) (*mcp.CallToolResult, any, error) {
	raw, err := apiRequest(method, path, body)
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}, nil, nil
}
