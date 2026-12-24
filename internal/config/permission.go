package config

// PermissionRule maps a command glob pattern to an action.
type PermissionRule struct {
	Match  string `yaml:"match"`
	Action string `yaml:"action"`
	Reason string `yaml:"reason"`
}
