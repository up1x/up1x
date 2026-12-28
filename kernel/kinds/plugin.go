package kinds

import "github.com/up1x/up1x/kernel/object"

// The conditions of a Plugin.
const (
	// ConditionInstalled is True once the Package of the plugin is
	// installed and its program is in place.
	ConditionInstalled = "Installed"
	// ConditionReady is True while an instance of the plugin runs and
	// answers, and False once one was stopped for a fault.
	ConditionReady = "Ready"
)

// PluginSpec is the spec of a Plugin, which the kernel writes for every
// Package that has a plugin. The Plugin has the name of its Package.
type PluginSpec struct {
	// Package is the name of the Package that brings the plugin.
	Package string `json:"package"`
	// Version is the version of that Package.
	Version string `json:"version,omitzero"`
	// Entry is the program of the plugin, relative to the Package, and empty for
	// a plugin of up1x, which up1x itself runs.
	Entry string `json:"entry,omitzero"`
	// Permissions are the permissions the manifest of the Package asks
	// for.
	Permissions []string `json:"permissions,omitzero"`
}

// PluginStatus is the status of a Plugin, which only the kernel writes.
type PluginStatus struct {
	Conditions   []object.Condition `json:"conditions,omitzero"`
	RestartCount int                `json:"restartCount,omitzero"`
	// LastError is why the last instance stopped for a fault.
	LastError string `json:"lastError,omitzero"`
	// ProtocolVersion is what the last instance chose in initialize.
	ProtocolVersion    string   `json:"protocolVersion,omitzero"`
	GrantedPermissions []string `json:"grantedPermissions,omitzero"`
	// Roles are what the last instance said it serves.
	Roles *Roles `json:"roles,omitzero"`
}
