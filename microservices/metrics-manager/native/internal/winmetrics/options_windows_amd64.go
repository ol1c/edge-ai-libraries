package winmetrics

type Options struct {
	RAPL, PowerstatExtra, Turbostat, Temperature bool
	Interrupts, Network, NetworkVirtual, Storage bool
}
