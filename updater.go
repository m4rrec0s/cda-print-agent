package main

import (
	"bytes"
	"crypto"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/minio/selfupdate"
)

// updatePublicKey is an optional base64 ed25519 public key embedded at build time:
//
//	-ldflags "-X main.updatePublicKey=<base64>"
//
// When set, every update must carry a valid signature over the raw binary.
var updatePublicKey = ""

type VersionInfo struct {
	Version      string `json:"version"`
	DownloadURL  string `json:"downloadUrl"`
	ReleaseNotes string `json:"releaseNotes"`
	// SHA256 is the lowercase hex SHA-256 of the binary. Required.
	SHA256 string `json:"sha256"`
	// Signature is the base64 ed25519 signature over the raw binary. Required when updatePublicKey is embedded.
	Signature string `json:"signature,omitempty"`
}

var (
	knownUpdatesMu sync.Mutex
	knownUpdates   = make(map[string]VersionInfo)
)

// rememberUpdate records update metadata received from the backend so that ApplyUpdate can verify the
// binary against server-provided checksums instead of anything the UI passes in.
func rememberUpdate(info VersionInfo) {
	knownUpdatesMu.Lock()
	defer knownUpdatesMu.Unlock()
	knownUpdates[info.DownloadURL] = info
}

func lookupUpdate(downloadURL string) (VersionInfo, bool) {
	knownUpdatesMu.Lock()
	defer knownUpdatesMu.Unlock()
	info, ok := knownUpdates[downloadURL]
	return info, ok
}

// validateUpdateMetadata checks that the checksum (and the signature, when a key is embedded) are present and well formed.
func validateUpdateMetadata(info VersionInfo) ([]byte, []byte, error) {
	checksum, err := hex.DecodeString(strings.ToLower(strings.TrimSpace(info.SHA256)))
	if err != nil || len(checksum) != sha256.Size {
		return nil, nil, fmt.Errorf("atualização sem checksum sha256 válido")
	}
	var signature []byte
	if strings.TrimSpace(info.Signature) != "" {
		signature, err = base64.StdEncoding.DecodeString(strings.TrimSpace(info.Signature))
		if err != nil || len(signature) != ed25519.SignatureSize {
			return nil, nil, fmt.Errorf("assinatura de atualização inválida")
		}
	}
	if updatePublicKey != "" && signature == nil {
		return nil, nil, fmt.Errorf("atualização sem assinatura obrigatória")
	}
	return checksum, signature, nil
}

// verifyUpdateBinary verifies the SHA-256 checksum and, when a public key is embedded, the ed25519 signature.
func verifyUpdateBinary(binary []byte, checksum []byte, signature []byte) error {
	sum := sha256.Sum256(binary)
	if subtle.ConstantTimeCompare(sum[:], checksum) != 1 {
		return fmt.Errorf("checksum sha256 da atualização não confere")
	}
	if updatePublicKey == "" {
		return nil
	}
	publicKey, err := base64.StdEncoding.DecodeString(updatePublicKey)
	if err != nil || len(publicKey) != ed25519.PublicKeySize {
		return fmt.Errorf("chave pública de atualização embutida inválida")
	}
	if !ed25519.Verify(ed25519.PublicKey(publicKey), binary, signature) {
		return fmt.Errorf("assinatura da atualização não confere")
	}
	return nil
}

func CheckUpdate(apiURL string, agentKey string, currentVersion string) (*VersionInfo, error) {
	if apiURL == "" {
		return nil, nil
	}

	client := &http.Client{Timeout: 15 * time.Second}
	req, err := http.NewRequest(http.MethodGet, apiURL+"/api/agent/version", nil)
	if err != nil {
		return nil, fmt.Errorf("erro ao montar requisicao de versao: %w", err)
	}
	if agentKey != "" {
		req.Header.Set("X-API-Key", agentKey)
		req.Header.Set("X-Agent-Key", agentKey)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("erro ao verificar versao: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("backend retornou HTTP %d", resp.StatusCode)
	}

	var info VersionInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return nil, fmt.Errorf("erro ao decodificar resposta: %w", err)
	}

	if info.Version == "" || info.DownloadURL == "" || info.Version == currentVersion {
		return nil, nil
	}
	if _, _, err := validateUpdateMetadata(info); err != nil {
		return nil, err
	}

	rememberUpdate(info)
	return &info, nil
}

func ApplyUpdate(downloadURL string) error {
	info, ok := lookupUpdate(downloadURL)
	if !ok {
		return fmt.Errorf("atualização desconhecida: aguarde o anúncio do servidor")
	}
	checksum, signature, err := validateUpdateMetadata(info)
	if err != nil {
		return err
	}

	parsedURL, err := url.Parse(downloadURL)
	if err != nil || parsedURL.Host == "" || !isSecureUpdateURL(parsedURL) {
		return fmt.Errorf("URL de atualização inválida ou insegura")
	}

	req, err := http.NewRequest(http.MethodGet, downloadURL, nil)
	if err != nil {
		return fmt.Errorf("montar download de atualização: %w", err)
	}
	client := &http.Client{
		Timeout: 5 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if !isSecureUpdateURL(req.URL) {
				return fmt.Errorf("redirecionamento de atualização para URL insegura")
			}
			if len(via) >= 10 {
				return fmt.Errorf("muitos redirecionamentos de atualização")
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download falhou: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download retornou HTTP %d", resp.StatusCode)
	}
	if !isSecureUpdateURL(resp.Request.URL) {
		return fmt.Errorf("download de atualização não usou conexão segura")
	}

	const maxUpdateSize = 200 << 20
	binary, err := io.ReadAll(io.LimitReader(resp.Body, maxUpdateSize+1))
	if err != nil {
		return fmt.Errorf("ler binário da atualização: %w", err)
	}
	if len(binary) > maxUpdateSize {
		return fmt.Errorf("binário de atualização excede limite de %d MiB", maxUpdateSize>>20)
	}
	if len(binary) == 0 {
		return fmt.Errorf("binário de atualização vazio")
	}

	if err := verifyUpdateBinary(binary, checksum, signature); err != nil {
		return err
	}

	if err := selfupdate.Apply(bytes.NewReader(binary), selfupdate.Options{Checksum: checksum, Hash: crypto.SHA256}); err != nil {
		return fmt.Errorf("falha ao aplicar update: %w", err)
	}

	log.Printf("event=update_applied")
	return nil
}

func isSecureUpdateURL(candidate *url.URL) bool {
	if candidate == nil {
		return false
	}
	if strings.EqualFold(candidate.Scheme, "https") {
		return true
	}
	if !strings.EqualFold(candidate.Scheme, "http") {
		return false
	}
	host := strings.Trim(candidate.Hostname(), "[]")
	return strings.EqualFold(host, "localhost") || host == "127.0.0.1" || host == "::1"
}

func RestartApp() error {
	cmd := newHiddenCommand(os.Args[0], os.Args[1:]...)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("falha ao reiniciar: %w", err)
	}
	return nil
}
