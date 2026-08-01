package codex

import (
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/chenhg5/cc-connect/core"
)

type stagedCodexFile struct {
	path         string
	originalName string
}

// stageCodexFiles writes user uploads to an ASCII-only staging layout. Some
// Windows tools cannot reliably reopen paths containing non-ASCII attachment
// names even though Go saved the file successfully. The original name is kept
// only as display metadata in the prompt.
func stageCodexFiles(workDir string, files []core.FileAttachment) (staged []stagedCodexFile, err error) {
	if len(files) == 0 {
		return nil, nil
	}

	absWorkDir, err := filepath.Abs(workDir)
	if err != nil {
		return nil, fmt.Errorf("codex: resolve attachment work dir: %w", err)
	}
	root := filepath.Join(absWorkDir, ".cc-connect", "files")
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("codex: create attachment staging root: %w", err)
	}

	stageDir, err := os.MkdirTemp(root, "msg_")
	if err != nil {
		return nil, fmt.Errorf("codex: create attachment staging dir: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(stageDir)
		}
	}()

	staged = make([]stagedCodexFile, 0, len(files))
	for i, file := range files {
		ext := safeAttachmentExtension(file.FileName, file.MimeType)
		name := fmt.Sprintf("file_%03d%s", i+1, ext)
		path := filepath.Join(stageDir, name)
		if err := os.WriteFile(path, file.Data, 0o644); err != nil {
			return nil, fmt.Errorf("codex: stage attachment %d: %w", i+1, err)
		}
		staged = append(staged, stagedCodexFile{
			path:         path,
			originalName: safeAttachmentDisplayName(file.FileName, name),
		})
	}

	committed = true
	return staged, nil
}

func appendCodexFileRefs(prompt string, files []stagedCodexFile) string {
	if len(files) == 0 {
		return prompt
	}
	if strings.TrimSpace(prompt) == "" {
		prompt = "Please analyze the attached file(s)."
	}

	var refs strings.Builder
	refs.WriteString("\n\nFiles were staged locally. Read each local_path; original_name is display metadata only:\n")
	for _, file := range files {
		refs.WriteString("- original_name=")
		refs.WriteString(strconv.Quote(file.originalName))
		refs.WriteString("; local_path=")
		refs.WriteString(strconv.Quote(file.path))
		refs.WriteByte('\n')
	}
	return prompt + strings.TrimRight(refs.String(), "\n")
}

func safeAttachmentExtension(fileName, mimeType string) string {
	ext := strings.TrimPrefix(filepath.Ext(filepath.Base(strings.ReplaceAll(fileName, "\\", "/"))), ".")
	if isASCIIAlphaNumeric(ext) && len(ext) <= 12 {
		return "." + strings.ToLower(ext)
	}

	if extensions, err := mime.ExtensionsByType(strings.TrimSpace(mimeType)); err == nil {
		for _, candidate := range extensions {
			candidate = strings.TrimPrefix(candidate, ".")
			if isASCIIAlphaNumeric(candidate) && len(candidate) <= 12 {
				return "." + strings.ToLower(candidate)
			}
		}
	}
	return ""
}

func isASCIIAlphaNumeric(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r > unicode.MaxASCII || !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

func safeAttachmentDisplayName(fileName, fallback string) string {
	name := filepath.Base(strings.ReplaceAll(fileName, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(name))
	if name == "" || name == "." || name == ".." {
		return fallback
	}
	runes := []rune(name)
	if len(runes) > 255 {
		name = string(runes[:255])
	}
	return name
}
