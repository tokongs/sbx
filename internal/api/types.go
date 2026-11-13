// Package api defines the sbxd wire types and a Go client for the sbxd unix socket API.
package api

import (
	"fmt"
	"regexp"
	"time"
)

// DefaultSocket is where sbxd listens unless configured otherwise.
const DefaultSocket = "/run/sbx/sbx.sock"

// ShellPort is the guest vsock port sbx root filesystems serve an interactive shell on.
const ShellPort = 1024

// SbxInit is where sbx installs its init program in root filesystems built from container images.
const SbxInit = "/sbin/sbx-init"

// MCPPort is the host vsock port guests connect to for the MCP servers their sandbox is offered. The guest sends the
// server's name on a line of its own and gets back "ok" or "error <reason>" on one, followed by the server's stdio.
const MCPPort = 1027

// MCPSocket is where the MCP service of the user with the given UID listens for connections from sbxd, which
// forwards sandboxes' MCP connections to the service of the user who launched them.
func MCPSocket(uid int) string {
	return fmt.Sprintf("/run/user/%d/sbx/mcp.sock", uid)
}

// MCPHeader is the line sbxd sends the MCP service before a sandbox's connection: which sandbox it is from and which
// of the user's servers it asked for. The service answers like the guest expects, then relays the server's stdio.
type MCPHeader struct {
	SandboxID   string `json:"sandboxId"`
	SandboxName string `json:"sandboxName,omitempty"`
	Server      string `json:"server"`
}

// mcpNamePattern matches MCP server names. They are passed to agents' configuration and command lines, so they are
// kept simple.
var mcpNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// ValidMCPName reports whether name can name an MCP server.
func ValidMCPName(name string) bool {
	return mcpNamePattern.MatchString(name)
}

// ImageConfigPath is where sbx-init reads the container image configuration in the guest.
const ImageConfigPath = "/etc/sbx/image.json"

// NetworkAllowLabel is the container image label whose comma-separated value is an environment's default network
// allowlist.
const NetworkAllowLabel = "sbx.network.allow"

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

	// NetworkAllow is the network allowlist sandboxes from this image get unless their launch sets one. See
	// Network.Allow.
	NetworkAllow []string `json:"networkAllow,omitempty"`
}

// ContainerConfig is the part of a container image's configuration that sandboxes built from it use. Its JSON
// matches the Config object of "docker image inspect".
type ContainerConfig struct {
	Env        []string          `json:"Env,omitempty"`
	WorkingDir string            `json:"WorkingDir,omitempty"`
	User       string            `json:"User,omitempty"`
	Labels     map[string]string `json:"Labels,omitempty"`
}

// Network is a sandbox's network access. A sandbox with an empty allowlist gets no network device at all. Otherwise
// it gets a NATed IPv4 interface whose traffic sbxd's firewall drops unless the allowlist permits it, and a DNS
// resolver that only answers for allowed names.
type Network struct {
	// Allow lists the destinations the sandbox may connect to. Each entry is a host name ("github.com"), a wildcard
	// for its subdomains ("*.github.com"), an IPv4 address or CIDR range ("203.0.113.0/24"), each with an optional
	// ":port", or "*" for every public address. Entries without a port allow ports 80 and 443. Ports apply to TCP
	// and UDP. Host and link-local addresses are never reachable, and private ranges only through entries that name
	// them.
	Allow []string `json:"allow"`
}

// NetworkInterface is the host side of a sandbox's network device.
type NetworkInterface struct {
	// Tap is the host's tap device for the sandbox.
	Tap string `json:"tap"`
	// HostIP is the tap's address on the host, which is the guest's gateway and DNS server.
	HostIP string `json:"hostIp"`
	// GuestIP is the sandbox's address.
	GuestIP string `json:"guestIp"`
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

// Sandbox is a Firecracker VM and its disk. A stopped sandbox keeps its disk and can be started again until it is
// destroyed.
type Sandbox struct {
	ID string `json:"id"`
	// Name is an optional unique name that commands accept in place of the ID.
	Name       string       `json:"name,omitempty"`
	KernelID   string       `json:"kernelId"`
	RootfsID   string       `json:"rootfsId"`
	State      SandboxState `json:"state"`
	Error      string       `json:"error,omitempty"`
	PID        int          `json:"pid"`
	SocketPath string       `json:"socketPath"`
	CreatedAt  time.Time    `json:"createdAt"`
	StartedAt  time.Time    `json:"startedAt"`
	Network    Network      `json:"network"`

	// Interface is the sandbox's network device, if it has one.
	Interface *NetworkInterface `json:"interface,omitempty"`

	Resources Resources `json:"resources"`

	// MCP names the MCP servers of the user who launched the sandbox that it may use; see LaunchRequest.MCP.
	MCP []string `json:"mcp,omitempty"`

	// OwnerUID is the user who launched the sandbox, whose MCP service its MCP connections go to. sbxd takes it from
	// the launching connection.
	OwnerUID int `json:"ownerUid"`

	// DiskUsage is how many bytes the sandbox's files take on the host: its disk, kernel and logs. Listing sandboxes
	// fills it in.
	DiskUsage int64 `json:"diskUsage,omitempty"`

	// Boot is what sbxd needs to boot the sandbox again, independent of the registry images it was created from.
	Boot BootConfig `json:"boot"`
}

// BootConfig is a sandbox's own copy of what it boots from.
type BootConfig struct {
	// Kernel and Disk are paths on the host.
	Kernel   string `json:"kernel"`
	Disk     string `json:"disk"`
	ReadOnly bool   `json:"readOnly,omitempty"`
	// Init is the program the guest kernel starts as PID 1; empty means the kernel's default.
	Init string `json:"init,omitempty"`
}

// Resources are the CPUs, memory and disk space a sandbox gets. Zero values pick the defaults.
type Resources struct {
	CPUs      int `json:"cpus,omitempty"`
	MemoryMiB int `json:"memoryMiB,omitempty"`
	// DiskGiB is the size of the sandbox's root filesystem. Images smaller than this grow to it when the sandbox is
	// created; larger ones keep their size. Read-only images can't grow.
	DiskGiB int `json:"diskGiB,omitempty"`
}

// DownloadRequest asks the daemon to download an image from a URL.
type DownloadRequest struct {
	Kind ImageKind `json:"kind"`
	Name string    `json:"name"`
	URL  string    `json:"url"`
}

// LaunchRequest asks the daemon to create a sandbox from registry images and boot it.
type LaunchRequest struct {
	KernelID string `json:"kernelId"`
	RootfsID string `json:"rootfsId"`

	// Name optionally names the sandbox. It must be unique among sandboxes.
	Name string `json:"name,omitempty"`

	Resources Resources `json:"resources,omitzero"`

	// Network overrides the rootfs image's default network access when set.
	Network *Network `json:"network,omitempty"`

	// MCP names MCP servers that the launching user's MCP service runs on the host, which the sandbox may connect to
	// over vsock. The servers run as that user, with their credentials, which never enter the sandbox.
	MCP []string `json:"mcp,omitempty"`
}

// Error is the body of every non-2xx response.
type Error struct {
	Error string `json:"error"`
}

// Storage describes the filesystem sbxd keeps images and sandboxes on.
type Storage struct {
	// Dir is sbxd's data directory.
	Dir string `json:"dir"`
	// Free is how many bytes are left for sandboxes and images to grow into, and Total the filesystem's size.
	Free  int64 `json:"free"`
	Total int64 `json:"total"`
}
