package handler

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/pem"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"unicode/utf8"

	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

const maxMITMDumpPreviewBytes = 4 << 10

func (h *manageableAdminHandler) buildDiagnosticsData(ctx context.Context, mitmStatus *domainmitm.Status) model.DiagnosticsData {
	buildVer := "devel"
	goVer := runtime.Version()
	if info, ok := debug.ReadBuildInfo(); ok {
		if info.Main.Version != "" {
			buildVer = info.Main.Version
		}
		if info.GoVersion != "" {
			goVer = info.GoVersion
		}
	}
	data := model.DiagnosticsData{
		BuildVersion:       buildVer,
		GoVersion:          goVer,
		Editable:           h.catalog != nil,
		CredentialEditable: h.credentials != nil && h.credentials.Editable(),
	}
	if mitmStatus != nil {
		st := *mitmStatus
		data.MITMListenAddr = st.ListenAddr
		data.MITMIsAdmin = st.IsAdmin
		data.MITMCertPath = st.CertPath
		data.MITMCertFingerprint = readCertSHA1(st.CertPath)
		for _, dump := range readRecentMITMDumps(st.CertPath) {
			data.Dumps = append(data.Dumps, model.MITMDumpView{Name: dump.Name, Size: dump.Size, Preview: dump.Preview})
		}
	}
	return data
}

func readCertSHA1(certPath string) string {
	if certPath == "" {
		return ""
	}
	raw, err := os.ReadFile(certPath)
	if err != nil {
		return ""
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return ""
	}
	sum := sha1.Sum(block.Bytes)
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

func readRecentMITMDumps(certPath string) []model.MITMDumpView {
	if certPath == "" {
		return nil
	}
	// certPath is <dataDir>/mitm/rootCA.crt; dumps live in <dataDir>/logs/mitm.
	dumpDir := filepath.Join(filepath.Dir(filepath.Dir(certPath)), "logs", "mitm")
	entries, err := os.ReadDir(dumpDir)
	if err != nil {
		return nil
	}
	var files []os.DirEntry
	for _, e := range entries {
		if !e.IsDir() {
			files = append(files, e)
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name() > files[j].Name() })
	if len(files) > 10 {
		files = files[:10]
	}
	out := make([]model.MITMDumpView, 0, len(files))
	for _, f := range files {
		info, err := f.Info()
		if err != nil {
			continue
		}
		raw := readFilePrefix(filepath.Join(dumpDir, f.Name()), maxMITMDumpPreviewBytes)
		out = append(out, model.MITMDumpView{
			Name:    f.Name(),
			Size:    info.Size(),
			Preview: truncateUTF8(raw, 400),
		})
	}
	return out
}

// readFilePrefix reads at most limit bytes so previewing large diagnostics
// dumps never loads the whole file into memory.
func readFilePrefix(path string, limit int64) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, limit))
	if err != nil {
		return ""
	}
	return string(raw)
}

func truncateUTF8(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for idx := range s {
		if count == maxRunes {
			return s[:idx] + "..."
		}
		count++
	}
	return s
}
