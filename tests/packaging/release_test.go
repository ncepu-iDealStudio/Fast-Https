package packaging

import (
	"maps"
	"slices"
	"testing"

	"go.yaml.in/yaml/v3"
)

type releaseBuild struct {
	ID, Main, Binary string
	Goos, Goarch     []string
}

type content struct{ Src, Dst, Type string }

type product struct {
	ID, Bindir   string
	PackageName  string `yaml:"package_name"`
	IDs, Formats []string
	Contents     []content
}

type release struct {
	Builds          []releaseBuild
	Archives, Nfpms []product
}

func readRelease(t *testing.T) release {
	t.Helper()
	var r release
	if err := yaml.Unmarshal([]byte(readPkgFile(t, "build/goreleaser.yaml")), &r); err != nil {
		t.Fatalf("build/goreleaser.yaml: %v", err)
	}
	return r
}

func checkSet(t *testing.T, field string, got, want []string) {
	t.Helper()
	if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		t.Errorf("%s = %v; want %v", field, got, want)
	}
}

func TestGoreleaserReleaseLayout(t *testing.T) {
	r := readRelease(t)
	builds := map[string]releaseBuild{}
	for _, b := range r.Builds {
		if _, ok := builds[b.ID]; ok {
			t.Fatalf("duplicate build %s", b.ID)
		}
		builds[b.ID] = b
	}
	arches := []string{"amd64", "arm64"}
	var used []string
	for _, group := range []struct {
		products []product
		want     []string
	}{
		{r.Archives, []string{"unix", "windows-amd64", "windows-arm64"}},
		{r.Nfpms, []string{"linux-packages"}},
	} {
		var actual []string
		for _, p := range group.products {
			actual = append(actual, p.ID)
			t.Run(p.ID, func(t *testing.T) {
				suffix := p.ID
				os, arch, formats := []string{"windows"}, arches, []string{"zip"}
				switch p.ID {
				case "unix":
					os, formats = []string{"linux", "darwin"}, []string{"tar.gz"}
				case "windows-amd64":
					arch = []string{"amd64"}
				case "windows-arm64":
					arch = []string{"arm64"}
				case "linux-packages":
					suffix, os, formats = "linux-pkg", []string{"linux"}, []string{"deb", "rpm", "apk"}
					if p.PackageName != "fast-https" || p.Bindir != "/usr/bin" {
						t.Errorf("unexpected package %q, bindir %q", p.PackageName, p.Bindir)
					}
				default:
					t.Fatalf("unexpected product %s", p.ID)
				}
				checkSet(t, "formats", p.Formats, formats)
				var ids []string
				for _, component := range []struct{ prefix, binary, main string }{
					{"", "fast-https", "./fast-https.go"}, {"monitor-", "fast-https-monitor", "./monitor"}, {"agent-", "fast-https-agent", "./agent"},
				} {
					id := component.prefix + suffix
					ids = append(ids, id)
					b, ok := builds[id]
					if !ok {
						t.Errorf("missing build %s", id)
						continue
					}
					if b.Binary != component.binary || b.Main != component.main {
						t.Errorf("build %s: binary=%q main=%q", id, b.Binary, b.Main)
					}
					checkSet(t, id+".goos", b.Goos, os)
					checkSet(t, id+".goarch", b.Goarch, arch)
				}
				checkSet(t, "ids", p.IDs, ids)
				used = append(used, ids...)
			})
		}
		checkSet(t, "product IDs", actual, group.want)
	}
	checkSet(t, "build IDs", slices.Collect(maps.Keys(builds)), used)
}

func checkPackagedService(t *testing.T, name string) {
	t.Helper()
	r := readRelease(t)
	if len(r.Nfpms) == 0 {
		t.Fatal("missing Linux packages")
	}
	unit := "fast-https-" + name + ".service"
	for _, p := range r.Nfpms {
		t.Run(p.ID, func(t *testing.T) {
			for _, want := range []content{
				{"build/packaging/systemd/" + unit, "/usr/lib/systemd/system/" + unit, ""},
				{"build/packaging/" + name + ".json", "/etc/fast-https/" + name + ".json", "config|noreplace"},
			} {
				var found []content
				for _, c := range p.Contents {
					if c.Dst == want.Dst {
						found = append(found, c)
					}
				}
				if !slices.Equal(found, []content{want}) {
					t.Errorf("%s: got %v; want %v", want.Dst, found, want)
				}
			}
		})
	}
}
