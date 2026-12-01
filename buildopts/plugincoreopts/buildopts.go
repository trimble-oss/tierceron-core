package plugincoreopts

type Option func(*OptionsBuilder)

type OptionsBuilder struct {
	IsPluginHardwired func() bool
}

func LoadOptions() Option {
	return func(optionsBuilder *OptionsBuilder) {
		optionsBuilder.IsPluginHardwired = IsPluginHardwired
	}
}

var BuildOptions *OptionsBuilder

func ResolveRegionAlias(region string) string {
	switch region {
	case "US", "dev":
		if BuildOptions.IsPluginHardwired() {
			return "west"
		}
		return "east"
	case "qa":
		if BuildOptions.IsPluginHardwired() {
			return "east"
		}
		return "west"
	default:
		return region
	}
}

func NewOptionsBuilder(opts ...Option) {
	BuildOptions = &OptionsBuilder{}
	for _, opt := range opts {
		opt(BuildOptions)
	}
}

func init() {
	NewOptionsBuilder(LoadOptions())
}
