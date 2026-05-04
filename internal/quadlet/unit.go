package quadlet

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
