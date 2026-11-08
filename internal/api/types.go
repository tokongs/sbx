// Package api defines the sbxd wire types and a Go client for the sbxd unix socket API.
package api

import "time"

// DefaultSocket is where sbxd listens unless configured otherwise.
const DefaultSocket = "/run/sbx/sbx.sock"

// ShellPort is the guest vsock port sbx root filesystems serve an interactive shell on.
const ShellPort = 1024

// SbxInit is where sbx installs its init program in root filesystems built from container images.
const SbxInit = "/sbin/sbx-init"

// ImageConfigPath is where sbx-init reads the container image configuration in the guest.
const ImageConfigPath = "/etc/sbx/image.json"

// ShellProtocol is the HTTP upgrade protocol of a sandbox shell connection. After the upgrade, the connection carries
// the terminal's raw bytes in both directions until the shell exits.
const ShellProtocol = "sbx-shell"

// ImageKind is the role an image plays when booting a sandbox.
type ImageKind string

const (
	// ImageKindKernel is an uncompressed vmlinux ELF kernel.
	ImageKindKernel ImageKind = "kernel"
	// ImageKindRootfs is a root filesystem image (ext4 or squashfs).
	ImageKindRootfs ImageKind = "rootfs"
)

// Image formats detected from file contents.
const (
	FormatELF      = "elf"
	FormatExt4     = "ext4"
	FormatSquashfs = "squashfs"
)

// Image is a kernel or root filesystem stored in the registry.
type Image struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Kind    ImageKind `json:"kind"`
	Format  string    `json:"format"`
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	SHA256  string    `json:"sha256"`
	Source  string    `json:"source"`
	AddedAt time.Time `json:"addedAt"`

	// Init is the program the guest kernel starts as PID 1. Empty means the kernel's default, /sbin/init.
	Init string `json:"init,omitempty"`
}

// ContainerConfig is the part of a container image's configuration that sandboxes built from it use. Its JSON
// matches the Config object of "docker image inspect".
type ContainerConfig struct {
	Env        []string `json:"Env,omitempty"`
	WorkingDir string   `json:"WorkingDir,omitempty"`
	User       string   `json:"User,omitempty"`
}

// ReadOnly reports whether the image can only be attached as a read-only drive.
func (i Image) ReadOnly() bool {
	return i.Format == FormatSquashfs
}

// CatalogEntry is a prebuilt image published by the Firecracker CI.
type CatalogEntry struct {
	Name      string    `json:"name"`
	Kind      ImageKind `json:"kind"`
	URL       string    `json:"url"`
	Size      int64     `json:"size"`
	Installed bool      `json:"installed"`
}

// Catalog lists the CI images available for the daemon's host.
type Catalog struct {
	CIVersion string         `json:"ciVersion"`
	Arch      string         `json:"arch"`
	Entries   []CatalogEntry `json:"entries"`
}

// Progress phases.
const (
	PhaseDownloading = "downloading"
	PhaseConverting  = "converting"
)

// DownloadProgress reports how far an image download has got. Total is -1 when the server sent no length.
type DownloadProgress struct {
	URL      string `json:"url"`
	Phase    string `json:"phase"`
	Received int64  `json:"received"`
	Total    int64  `json:"total"`
}

// SandboxState is the lifecycle state of a sandbox.
type SandboxState string

const (
	SandboxRunning SandboxState = "running"
	SandboxStopped SandboxState = "stopped"
)

// Sandbox is a running or exited Firecracker VM.
type Sandbox struct {
	ID         string       `json:"id"`
	KernelID   string       `json:"kernelId"`
	RootfsID   string       `json:"rootfsId"`
	State      SandboxState `json:"state"`
	Error      string       `json:"error,omitempty"`
	PID        int          `json:"pid"`
	SocketPath string       `json:"socketPath"`
	StartedAt  time.Time    `json:"startedAt"`
}

// DownloadRequest asks the daemon to download an image from a URL.
type DownloadRequest struct {
	Kind ImageKind `json:"kind"`
	Name string    `json:"name"`
	URL  string    `json:"url"`
}

// LaunchRequest asks the daemon to boot a sandbox from registry images.
type LaunchRequest struct {
	KernelID string `json:"kernelId"`
	RootfsID string `json:"rootfsId"`
}

// Error is the body of every non-2xx response.
type Error struct {
	Error string `json:"error"`
}
