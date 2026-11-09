package registry

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/tokongs/sbx/internal/api"
)

// ciBucketURL is the public S3 bucket the Firecracker project publishes its CI kernels and root filesystems to.
// Path-style addressing is used because the dotted bucket name breaks TLS for virtual-host URLs.
const ciBucketURL = "https://s3.amazonaws.com/spec.ccfc.min"

var (
	ciVersionRe  = regexp.MustCompile(`^firecracker-ci/v(\d+)\.(\d+)/$`)
	fcVersionRe  = regexp.MustCompile(`v(\d+)\.(\d+)`)
	ciKernelRe   = regexp.MustCompile(`^vmlinux-\d+\.\d+\.\d+(-[a-z0-9-]+)?$`)
	ciRootfsRe   = regexp.MustCompile(`^([a-z0-9]+-[0-9.]+)\.(squashfs|ext4)$`)
	errNoCIImage = errors.New("no Firecracker CI images found")
)

// ListCatalog lists the Firecracker CI kernels and root filesystems matching the installed Firecracker version and
// host architecture.
func (r *Registry) ListCatalog(ctx context.Context) (api.Catalog, error) {
	arch, err := ciArch()
	if err != nil {
		return api.Catalog{}, err
	}

	version, err := r.pickCIVersion(ctx)
	if err != nil {
		return api.Catalog{}, err
	}

	prefix := fmt.Sprintf("firecracker-ci/%s/%s/", version, arch)

	objects, _, err := listBucket(ctx, prefix, true)
	if err != nil {
		return api.Catalog{}, err
	}

	installed := make(map[string]bool)
	for _, img := range r.ListImages("") {
		installed[img.Source] = true
	}

	cat := api.Catalog{CIVersion: version, Arch: arch}
	for _, obj := range objects {
		name := strings.TrimPrefix(obj.Key, prefix)

		var e api.CatalogEntry
		switch {
		case ciKernelRe.MatchString(name):
			e = api.CatalogEntry{Name: name, Kind: api.ImageKindKernel}
		case ciRootfsRe.MatchString(name):
			e = api.CatalogEntry{Name: ciRootfsRe.FindStringSubmatch(name)[1], Kind: api.ImageKindRootfs}
		default:
			continue
		}

		e.URL = ciBucketURL + "/" + obj.Key
		e.Size = obj.Size
		e.Installed = installed[e.URL]
		cat.Entries = append(cat.Entries, e)
	}

	slices.SortFunc(cat.Entries, func(a, b api.CatalogEntry) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(b.Name, a.Name))
	})

	return cat, nil
}

// InstallFromCatalog downloads a CI image into the registry. Squashfs root filesystems are converted to ext4 so
// sandboxes get a writable root.
func (r *Registry) InstallFromCatalog(ctx context.Context, entry api.CatalogEntry) (api.Image, error) {
	if !strings.HasPrefix(entry.URL, ciBucketURL+"/") {
		return api.Image{}, api.Invalidf("%q is not a Firecracker CI image", entry.URL)
	}

	if entry.Kind == api.ImageKindKernel || !strings.HasSuffix(entry.URL, ".squashfs") {
		return r.DownloadImage(ctx, entry.Kind, entry.Name, entry.URL)
	}

	if r.nameTaken(entry.Kind, entry.Name) {
		return api.Image{}, api.Invalidf("a %s named %q already exists", entry.Kind, entry.Name)
	}

	work, err := os.MkdirTemp(r.dir, ".catalog-*")
	if err != nil {
		return api.Image{}, fmt.Errorf("create work directory: %w", err)
	}
	defer os.RemoveAll(work)

	squashfs := filepath.Join(work, "rootfs.squashfs")
	if err := r.downloadFile(ctx, entry.URL, squashfs); err != nil {
		return api.Image{}, err
	}

	r.emit(api.DownloadProgress{URL: entry.URL, Phase: api.PhaseConverting, Total: -1})

	ext4, err := squashfsToExt4(ctx, squashfs, work)
	if err != nil {
		return api.Image{}, err
	}

	f, err := os.Open(ext4)
	if err != nil {
		return api.Image{}, err
	}
	defer f.Close()

	return r.add(entry.Kind, entry.Name, entry.URL, imageMeta{}, f)
}

// pickCIVersion returns the newest CI version (e.g. "v1.15") that is not newer than the installed Firecracker,
// falling back to the newest one available.
func (r *Registry) pickCIVersion(ctx context.Context) (string, error) {
	_, prefixes, err := listBucket(ctx, "firecracker-ci/", false)
	if err != nil {
		return "", err
	}

	type version struct{ major, minor int }

	var versions []version
	for _, p := range prefixes {
		m := ciVersionRe.FindStringSubmatch(p)
		if m == nil {
			continue
		}

		major, _ := strconv.Atoi(m[1])
		minor, _ := strconv.Atoi(m[2])
		versions = append(versions, version{major, minor})
	}

	if len(versions) == 0 {
		return "", errNoCIImage
	}

	slices.SortFunc(versions, func(a, b version) int {
		return cmp.Or(cmp.Compare(b.major, a.major), cmp.Compare(b.minor, a.minor))
	})

	best := versions[0]
	if installed, ok := installedFirecrackerVersion(ctx, r.firecrackerBin); ok {
		for _, v := range versions {
			if v.major < installed.major || (v.major == installed.major && v.minor <= installed.minor) {
				best = v
				break
			}
		}
	}

	return fmt.Sprintf("v%d.%d", best.major, best.minor), nil
}

func installedFirecrackerVersion(ctx context.Context, bin string) (struct{ major, minor int }, bool) {
	var v struct{ major, minor int }

	if bin == "" {
		return v, false
	}

	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return v, false
	}

	m := fcVersionRe.FindSubmatch(out)
	if m == nil {
		return v, false
	}

	v.major, _ = strconv.Atoi(string(m[1]))
	v.minor, _ = strconv.Atoi(string(m[2]))

	return v, true
}

func ciArch() (string, error) {
	switch runtime.GOARCH {
	case "amd64":
		return "x86_64", nil
	case "arm64":
		return "aarch64", nil
	}

	return "", fmt.Errorf("firecracker CI images are not published for %s", runtime.GOARCH)
}

type s3Object struct {
	Key  string `xml:"Key"`
	Size int64  `xml:"Size"`
}

// listBucket lists the CI bucket under prefix. Without recursive, only direct children are returned and
// sub-"directories" are returned as prefixes.
func listBucket(ctx context.Context, prefix string, recursive bool) ([]s3Object, []string, error) {
	var (
		objects  []s3Object
		prefixes []string
		token    string
	)

	for {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if !recursive {
			q.Set("delimiter", "/")
		}

		if token != "" {
			q.Set("continuation-token", token)
		}

		resp, err := httpGet(ctx, ciBucketURL+"/?"+q.Encode())
		if err != nil {
			return nil, nil, fmt.Errorf("list CI images: %w", err)
		}

		var res struct {
			Contents       []s3Object `xml:"Contents"`
			CommonPrefixes []struct {
				Prefix string `xml:"Prefix"`
			} `xml:"CommonPrefixes"`
			IsTruncated           bool   `xml:"IsTruncated"`
			NextContinuationToken string `xml:"NextContinuationToken"`
		}

		err = xml.NewDecoder(resp.Body).Decode(&res)
		resp.Body.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("parse CI image listing: %w", err)
		}

		objects = append(objects, res.Contents...)
		for _, p := range res.CommonPrefixes {
			prefixes = append(prefixes, p.Prefix)
		}

		if !res.IsTruncated {
			return objects, prefixes, nil
		}

		token = res.NextContinuationToken
	}
}

func httpGet(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: unexpected status %s", path.Base(url), resp.Status)
	}

	return resp, nil
}

func (r *Registry) downloadFile(ctx context.Context, url, dst string) error {
	body, err := r.openDownload(ctx, url)
	if err != nil {
		return fmt.Errorf("download image: %w", err)
	}
	defer body.Close()

	f, err := os.Create(dst)
	if err != nil {
		return err
	}

	if _, err := io.Copy(f, body); err != nil {
		f.Close()
		return fmt.Errorf("download image: %w", err)
	}

	return f.Close()
}

// squashfsToExt4 unpacks a squashfs image and repacks it as an ext4 image with some free space.
func squashfsToExt4(ctx context.Context, squashfs, work string) (string, error) {
	if _, err := exec.LookPath("unsquashfs"); err != nil {
		return "", errors.New("converting the CI rootfs to ext4 needs unsquashfs: install squashfs-tools")
	}

	// Unpacking as a regular user would make every file in the guest owned by that user.
	if os.Geteuid() != 0 {
		return "", errors.New("converting the CI rootfs to ext4 must run as root to preserve file ownership")
	}

	root := filepath.Join(work, "root")
	if out, err := exec.CommandContext(ctx, "unsquashfs", "-q", "-d", root, squashfs).CombinedOutput(); err != nil {
		return "", fmt.Errorf("unsquashfs: %w: %s", err, out)
	}

	return dirToExt4(ctx, root, work, 0)
}

// dirToExt4 packs the directory root into <work>/rootfs.ext4, leaving half the contents' size plus extra bytes free.
func dirToExt4(ctx context.Context, root, work string, extra int64) (string, error) {
	used, err := dirSize(root)
	if err != nil {
		return "", fmt.Errorf("measure rootfs: %w", err)
	}

	const mib = 1 << 20

	size := max(used+used/2+256*mib+extra, 1024*mib)
	size = (size + mib - 1) / mib * mib

	ext4 := filepath.Join(work, "rootfs.ext4")

	f, err := os.Create(ext4)
	if err != nil {
		return "", err
	}

	if err := f.Truncate(size); err != nil {
		f.Close()
		return "", err
	}

	if err := f.Close(); err != nil {
		return "", err
	}

	if out, err := exec.CommandContext(ctx, "mkfs.ext4", "-q", "-F", "-d", root, ext4).CombinedOutput(); err != nil {
		return "", fmt.Errorf("mkfs.ext4: %w: %s", err, out)
	}

	return ext4, nil
}

func dirSize(root string) (int64, error) {
	var total int64

	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		info, err := d.Info()
		if err != nil {
			return err
		}

		if info.Mode().IsRegular() {
			total += info.Size()
		}

		return nil
	})

	return total, err
}
