package run

import (
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"slices"
)

// ApplicationRequirements reports validated composition facts without starting
// code or approving capabilities. Hosts can present and compare these requests
// against explicit placement policy instead of trusting presentation metadata.
type ApplicationRequirements struct {
	Identity     ApplicationCompositionIdentity `json:"identity"`
	Cells        []string                       `json:"cells"`
	Capabilities []string                       `json:"capabilities"`
	HostConsumes []string                       `json:"host_consumes"`
}

func InspectApplicationRequirements(path string) (ApplicationRequirements, error) {
	app, err := manifest.LoadApp(path)
	if err != nil {
		return ApplicationRequirements{}, err
	}
	out := ApplicationRequirements{Identity: applicationCompositionIdentity(app)}
	cells, caps, host := map[string]bool{}, map[string]bool{}, map[string]bool{}
	collect := func(c *manifest.CellSpec) {
		cells[c.Name] = true
		for _, v := range c.Capabilities {
			caps[v] = true
		}
		for _, v := range c.HostConsumes {
			host[v] = true
		}
	}
	for _, c := range app.Cells.Cells {
		collect(c)
	}
	for _, u := range app.ExecutionUnits {
		collect(u.Artifact)
	}
	for n := range cells {
		out.Cells = append(out.Cells, n)
	}
	for n := range caps {
		out.Capabilities = append(out.Capabilities, n)
	}
	for n := range host {
		out.HostConsumes = append(out.HostConsumes, n)
	}
	slices.Sort(out.Cells)
	slices.Sort(out.Capabilities)
	slices.Sort(out.HostConsumes)
	return out, nil
}
