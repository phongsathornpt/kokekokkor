package model

// MITMDumpView is one recent debug dump preview.
type MITMDumpView struct {
	Name    string
	Size    int64
	Preview string
}

// DiagnosticsData is the diagnostics feature contract.
type DiagnosticsData struct {
	BuildVersion        string
	GoVersion           string
	Editable            bool
	CredentialEditable  bool
	MITMListenAddr      string
	MITMIsAdmin         bool
	MITMCertPath        string
	MITMCertFingerprint string
	Dumps               []MITMDumpView
}
