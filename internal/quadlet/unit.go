package quadlet

// LongRunning reports whether a Quadlet kind generates a unit that should
// remain active in steady-state.
//
// Container/Pod/Kube units run a long-lived process and "active" is the only
// healthy state — drift detection (failed/inactive → restart/start) makes
// sense for them.
//
// Build/Image/Volume/Network units are oneshot: they invoke `podman build`,
// `podman pull`, or `podman {volume,network} create`, exit successfully, and
// then sit idle until the next change. Treating "inactive" as drift would
// cause us to re-run every build on every apply.
func (k Kind) LongRunning() bool {
	switch k {
	case KindContainer, KindPod, KindKube:
		return true
	}
	return false
}

// UnitName returns the systemd unit name that the Quadlet generator produces
// for a given source file. This mirrors the suffix rules used by
// /usr/lib/systemd/system-generators/podman-system-generator.
//
// We don't parse [Service] overrides (e.g. a custom Service= in a .kube unit)
// for the MVP — the default mapping covers the overwhelming majority of real-world
// quadlet usage.
func (s Source) UnitName() string {
	switch s.Kind {
	case KindContainer, KindKube:
		return s.Name + ".service"
	case KindVolume:
		return s.Name + "-volume.service"
	case KindNetwork:
		return s.Name + "-network.service"
	case KindPod:
		return s.Name + "-pod.service"
	case KindImage:
		return s.Name + "-image.service"
	case KindBuild:
		return s.Name + "-build.service"
	default:
		return s.Name + ".service"
	}
}
