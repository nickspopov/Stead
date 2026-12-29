package phonegateway

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// identity is what a phone remembers of this computer: one address and one certificate.
type identity struct {
	addr netip.AddrPort
	cert tls.Certificate
	pin  [32]byte
}

// device is a phone by its public key. The matching private key never leaves it.
type device struct {
	key *ecdsa.PublicKey
	id  [32]byte
}

func newDevice(raw []byte) (device, error) {
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), raw)
	return device{key, sha256.Sum256(raw)}, err
}

// code is what the owner compares on both screens.
func (d device) code() string { return fmt.Sprintf("%X", d.id[:4]) }

// trust is the approved phone.
type trust struct {
	identity
	device
	paired time.Time
}

// record is trust.json. Sessions, invitations and challenges are never stored.
type record struct {
	Version     int       `json:"version"`
	Listen      string    `json:"listen"`
	Certificate []byte    `json:"certificate"`
	Key         []byte    `json:"key"`
	Phone       []byte    `json:"phone"`
	PairedAt    time.Time `json:"paired_at"`
}

const recordVersion = 1

// certificateLife outlasts a phone: the phone pins this certificate, so a new one needs a new pairing.
const certificateLife = 10 * 365 * 24 * time.Hour

// Dir holds the trust of the host at root. It is beside the root, not in it:
// a backup or a copy of a root carries no phone, so restoring one never
// brings back a phone that was revoked since.
func Dir(root string) (string, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	// In this order, as service.SocketPath: every name of a root means one record.
	canonical, err := filepath.EvalSymlinks(absolute)
	return canonical + ".phone", err
}

func recordPath(dir string) string { return filepath.Join(dir, "trust.json") }

// newPath is the record before it replaces trust.json.
func newPath(dir string) string { return recordPath(dir) + ".new" }

// load returns nil when no phone is paired.
func load(dir string) (*trust, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || !private(info) {
		return nil, fmt.Errorf("%s must be a directory of this user that is closed to others", dir)
	}
	file, err := os.OpenFile(recordPath(dir), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if info, err = file.Stat(); err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !private(info) {
		return nil, fmt.Errorf("%s must be a file of this user that is closed to others", recordPath(dir))
	}
	data, err := io.ReadAll(io.LimitReader(file, 64<<10))
	if err != nil {
		return nil, err
	}
	var r record
	if json.Unmarshal(data, &r) != nil || r.Version != recordVersion {
		return nil, fmt.Errorf("%s is damaged or from another version of Stead", recordPath(dir))
	}
	t, err := r.trust()
	if err != nil {
		return nil, fmt.Errorf("%s is damaged", recordPath(dir))
	}
	return t, nil
}

func (r record) trust() (*trust, error) {
	addr, err := netip.ParseAddrPort(r.Listen)
	if err != nil {
		return nil, err
	}
	if err = checkAddress(addr.Addr()); err != nil {
		return nil, err
	}
	if addr.Port() < 1024 {
		return nil, errors.New("not a port that a pairing uses")
	}
	key, err := x509.ParsePKCS8PrivateKey(r.Key)
	if err != nil {
		return nil, err
	}
	private, ok := key.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("not an ECDSA key")
	}
	leaf, err := x509.ParseCertificate(r.Certificate)
	if err != nil {
		return nil, err
	}
	if !private.PublicKey.Equal(leaf.PublicKey) {
		return nil, errors.New("the key is not of this certificate")
	}
	phone, err := newDevice(r.Phone)
	if err != nil {
		return nil, err
	}
	return &trust{newIdentity(addr, r.Certificate, private), phone, r.PairedAt}, nil
}

func save(dir string, t *trust) error {
	key, err := x509.MarshalPKCS8PrivateKey(t.cert.PrivateKey)
	if err != nil {
		return err
	}
	phone, err := t.key.Bytes()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(record{recordVersion, t.addr.String(), t.cert.Certificate[0], key, phone, t.paired}, "", "  ")
	if err != nil {
		return err
	}
	if err = os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || !private(info) {
		return fmt.Errorf("%s must be a directory of this user that is closed to others", dir)
	}
	if err = os.Remove(newPath(dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.OpenFile(newPath(dir), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(data, '\n'))
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err = os.Rename(newPath(dir), recordPath(dir)); err != nil {
		return err
	}
	return syncDirectory(dir)
}

// remove forgets the phone, also one whose record cannot be read. A record that
// the directory does not let go is emptied, so that it trusts nobody.
func remove(dir string) error {
	if info, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	for _, path := range []string{recordPath(dir), newPath(dir)} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			empty(path)
			return err
		}
	}
	if err := syncDirectory(dir); err != nil {
		return err
	}
	os.Remove(dir) // stays when the owner keeps something else in it
	return nil
}

// empty leaves a file with other names alone: a backup may share it. It may
// fail; remove reports an error in any case.
func empty(path string) {
	file, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && info.Mode().IsRegular() && stat.Nlink == 1 {
		file.Truncate(0)
		file.Sync()
	}
}

func syncDirectory(dir string) error {
	file, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}

func private(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid()) && info.Mode().Perm()&0077 == 0
}

func newIdentity(addr netip.AddrPort, der []byte, key *ecdsa.PrivateKey) identity {
	return identity{addr, tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, sha256.Sum256(der)}
}

func createIdentity(addr netip.AddrPort, now time.Time) (identity, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return identity{}, err
	}
	template := &x509.Certificate{
		SerialNumber: new(big.Int).SetBytes(random32()[:16]),
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(certificateLife),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{addr.Addr().AsSlice()},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	return newIdentity(addr, der, key), err
}
