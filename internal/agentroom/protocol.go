// Package agentroom implements the opt-in, ciphertext-only Agent room API.
package agentroom

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
)

const (
	Path           = "/agent/v1/rooms"
	MaxBody        = 1 << 20
	Protocol       = 1
	proposalHeader = "X-Agent-Applied-Proposal"
	outcomeHeader  = "X-Agent-Receipt-Outcome"
)

var (
	roomIDPattern  = regexp.MustCompile("^[0-9a-f]{20}$")
	tokenPattern   = regexp.MustCompile("^[A-Za-z0-9_-]{43}$")
	requestPattern = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")
)

type Invite struct {
	Protocol int    `json:"protocol"`
	Room     string `json:"room"`
	Server   string `json:"server"`
	Epoch    string `json:"epoch"`
	Key      string `json:"key"`
	Token    string `json:"token"`
}

type Root struct {
	Epoch    string `json:"epoch"`
	Revision uint64 `json:"revision"`
	Sealed   []byte `json:"sealed"`
}

type Create struct {
	Room  string `json:"room"`
	Token string `json:"token"`
	Root
}

type Commit struct {
	ID     string `json:"id"`
	Digest string `json:"digest"`
	Root
	Outcome []byte `json:"outcome,omitempty"`
}

type Receipt struct {
	ID        string `json:"id"`
	Digest    string `json:"digest"`
	Epoch     string `json:"epoch"`
	Revision  uint64 `json:"revision"`
	Proposal  string `json:"proposal,omitempty"`
	HasChange bool   `json:"-"`
}

func (c Commit) proposal() string {
	sum := sha256.Sum256(c.Sealed)
	return hex.EncodeToString(sum[:])
}

type Failure struct {
	Code string `json:"code"`
}

func (e *Failure) Error() string { return e.Code }

func (c *Client) NewInvite() Invite {
	return Invite{
		Protocol: Protocol,
		Server:   c.endpoint,
		Room:     hex.EncodeToString(randBytes(10)),
		Epoch:    hex.EncodeToString(randBytes(10)),
		Key:      base64.RawURLEncoding.EncodeToString(randBytes(16)),
		Token:    base64.RawURLEncoding.EncodeToString(randBytes(32)),
	}
}

func randBytes(n int) []byte {
	data := make([]byte, n)
	_, _ = rand.Read(data)
	return data
}

func ReadPrivate(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("credential input must be a private regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if len(data) > 4096 {
		return nil, errors.New("credential input exceeds size limit")
	}
	return data, err
}

func ReadCreateToken(path string) (string, error) {
	data, err := ReadPrivate(path)
	token := strings.TrimSpace(string(data))
	if err != nil || !tokenPattern.MatchString(token) {
		return "", errors.New("invalid Agent room create token file")
	}
	return token, nil
}

func (c *Client) ValidateInvite(i Invite) error {
	if i.Server != c.endpoint {
		return &Failure{"ACCESS_DENIED"}
	}
	if i.Protocol != Protocol || !roomIDPattern.MatchString(i.Room) ||
		!roomIDPattern.MatchString(i.Epoch) || !tokenPattern.MatchString(i.Token) {
		return &Failure{"INVALID_INPUT"}
	}
	_, err := i.aead()
	return err
}

func (i Invite) key() ([]byte, error) {
	key, err := base64.RawURLEncoding.Strict().DecodeString(i.Key)
	if err != nil || len(key) != 16 {
		return nil, &Failure{"KEY_REJECTED"}
	}
	return key, nil
}

func (i Invite) aead() (cipher.AEAD, error) {
	key, err := i.key()
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, &Failure{"KEY_REJECTED"}
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (i Invite) intentDigest(intent any) (string, error) {
	key, err := i.key()
	if err != nil {
		return "", err
	}
	macKey, err := hkdf.Key(sha256.New, key, nil, "agent-room/v1/intent/"+i.Room+"/"+i.Epoch, 32)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, macKey)
	if err := json.NewEncoder(mac).Encode(intent); err != nil {
		return "", err
	}
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func (i Invite) context(revision uint64) []byte {
	return fmt.Appendf(nil, "agent-room/v1/%s/%s/%d", i.Room, i.Epoch, revision)
}

func (i Invite) Seal(revision uint64, data []byte) (Root, error) {
	aead, err := i.aead()
	if err != nil {
		return Root{}, err
	}
	return Root{i.Epoch, revision, aead.Seal(nil, nil, data, i.context(revision))}, nil
}

func (i Invite) Open(root Root) ([]byte, error) {
	if root.Epoch != i.Epoch || root.Revision == 0 {
		return nil, &Failure{"UNSYNCED"}
	}
	aead, err := i.aead()
	if err != nil {
		return nil, err
	}
	data, err := aead.Open(nil, nil, root.Sealed, i.context(root.Revision))
	if err != nil {
		return nil, &Failure{"KEY_REJECTED"}
	}
	return data, nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func Decode(r io.Reader, value any) error {
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("expected one JSON value")
	}
	return nil
}
