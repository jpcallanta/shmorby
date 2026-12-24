package agent

import (
	"shmorby/internal/tools"
)

type liveApplier func(*ConfigOverrider, string) (string, error)

var liveAppliers = map[string]liveApplier{
	"provider": func(co *ConfigOverrider, value string) (string, error) {
		return co.setProvider(value)
	},
	"model": func(co *ConfigOverrider, value string) (string, error) {
		return co.setModel(value)
	},
	"apikey": func(co *ConfigOverrider, value string) (string, error) {
		return co.setAPIKey(value)
	},
	"agent.default": func(co *ConfigOverrider, value string) (string, error) {
		return co.setAgentDefault(value)
	},
	"agent.max_tool_iterations": func(
		co *ConfigOverrider, value string,
	) (string, error) {
		return co.setAgentMaxToolIterations(value)
	},
	"agent.shell": func(co *ConfigOverrider, value string) (string, error) {
		return co.setAgentShell(value)
	},
	"tools.timeout": func(co *ConfigOverrider, value string) (string, error) {
		return co.setToolsTimeout(value)
	},
	"tools.shell.enabled": func(
		co *ConfigOverrider, value string,
	) (string, error) {
		return co.setToolEnabled(tools.ToolShell, value,
			func(enabled bool) { co.cfg.Tools.Shell.Enabled = enabled },
			func() tools.Tool {
				return tools.NewShellTool(co.cfg.Agent.Shell,
					co.cfg.Scope.Workdir, co.cfg.Permission.Shell)
			})
	},
	"tools.sudo.enabled": func(
		co *ConfigOverrider, value string,
	) (string, error) {
		return co.setToolEnabled(tools.ToolSudo, value,
			func(enabled bool) { co.cfg.Tools.Sudo.Enabled = enabled },
			func() tools.Tool {
				t := tools.NewSudoTool(co.cfg.Permission.Sudo, nil)
				t.SetSudoAuth(tools.SudoAuth{
					Mode:         co.cfg.Tools.Sudo.Auth,
					PasswordFile: co.cfg.Tools.Sudo.PasswordFile,
					Askpass:      co.cfg.Tools.Sudo.Askpass,
				})
				return t
			})
	},
	"tools.aws.enabled": func(
		co *ConfigOverrider, value string,
	) (string, error) {
		return co.setToolEnabled(tools.ToolAWS, value,
			func(enabled bool) { co.cfg.Tools.AWS.Enabled = enabled },
			func() tools.Tool {
				return tools.NewAWSTool(co.cfg.Permission.AWS, nil)
			})
	},
	"permission.shell":      permissionApplier("permission.shell"),
	"permission.ssh":        permissionApplier("permission.ssh"),
	"permission.sudo":       permissionApplier("permission.sudo"),
	"permission.aws":        permissionApplier("permission.aws"),
	"permission.find":       permissionApplier("permission.find"),
	"permission.file_read":  permissionApplier("permission.file_read"),
	"permission.file_edit":  permissionApplier("permission.file_edit"),
	"permission.file_write": permissionApplier("permission.file_write"),
	"permission.grep":       permissionApplier("permission.grep"),
	"permission.interactive": func(
		co *ConfigOverrider, value string,
	) (string, error) {
		return co.setPermissionInteractive(value)
	},
	"tui.fullscreen": func(co *ConfigOverrider, value string) (string, error) {
		return co.setTUIFullscreen(value)
	},
	"tui.theme": func(co *ConfigOverrider, value string) (string, error) {
		return co.setTUITheme(value)
	},
	"tui.glamour.enabled": func(
		co *ConfigOverrider, value string,
	) (string, error) {
		return co.setTUIGlamour(value)
	},
	"tui.logging.default_level": func(
		co *ConfigOverrider, value string,
	) (string, error) {
		return co.setTUILogLevel(value)
	},
	"tui.logging.enabled": func(
		co *ConfigOverrider, value string,
	) (string, error) {
		return co.setTUILogEnabled(value)
	},
	"memory.auto_capture": func(
		co *ConfigOverrider, value string,
	) (string, error) {
		return co.setMemoryAutoCapture(value)
	},
	"context.mode": func(co *ConfigOverrider, value string) (string, error) {
		return co.setContextMode(value)
	},
	"context.enabled": func(
		co *ConfigOverrider, value string,
	) (string, error) {
		return co.setContextEnabled(value)
	},
	"context.threshold": func(
		co *ConfigOverrider, value string,
	) (string, error) {
		return co.setContextThreshold(value)
	},
	"context.offload_to_memory": func(
		co *ConfigOverrider, value string,
	) (string, error) {
		return co.setContextOffload(value)
	},
}

func permissionApplier(path string) liveApplier {
	return func(co *ConfigOverrider, value string) (string, error) {
		return co.setPermission(path, value)
	}
}
