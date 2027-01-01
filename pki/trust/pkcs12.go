package trust

import (
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"unicode/utf16"
)

var (
	oidData             = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 1}          //nolint:gochecknoglobals // not a constant type
	oidCertBag          = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 12, 10, 1, 3}  //nolint:gochecknoglobals // not a constant type
	oidX509Certificate  = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 22, 1}      //nolint:gochecknoglobals // not a constant type
	oidFriendlyName     = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 20}         //nolint:gochecknoglobals // not a constant type
	oidTrustedKeyUsage  = asn1.ObjectIdentifier{2, 16, 840, 1, 113894, 746875, 1, 1} //nolint:gochecknoglobals // not a constant type
	oidAnyExtendedUsage = asn1.ObjectIdentifier{2, 5, 29, 37, 0}                     //nolint:gochecknoglobals // not a constant type
)

type pfx struct {
	Version  int
	AuthSafe contentInfo
}

type contentInfo struct {
	Type    asn1.ObjectIdentifier
	Content []byte `asn1:"explicit,tag:0"`
}

type safeBag struct {
	ID         asn1.ObjectIdentifier
	Value      certBag     `asn1:"explicit,tag:0"`
	Attributes []attribute `asn1:"set"`
}

type certBag struct {
	ID    asn1.ObjectIdentifier
	Value []byte `asn1:"explicit,tag:0"`
}

type attribute struct {
	ID     asn1.ObjectIdentifier
	Values []asn1.RawValue `asn1:"set"`
}

// PKCS12 returns the bundle as a PKCS#12 trust store for Java: certificates
// only, each marked as trusted, without a password, encryption or checksum. The
// same bundle always gives the same bytes. It returns [ErrEmptyBundle] for an
// empty bundle.
func (b Bundle) PKCS12() ([]byte, error) {
	if b.Len() == 0 {
		return nil, ErrEmptyBundle
	}
	usage, err := asn1.Marshal(oidAnyExtendedUsage)
	if err != nil {
		return nil, fmt.Errorf("trust: encode trust store: %w", err)
	}
	bags := make([]safeBag, 0, b.Len())
	for _, c := range b.certs {
		cert, err := x509.ParseCertificate(c.der)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidCertificate, err)
		}
		bags = append(bags, safeBag{
			ID:    oidCertBag,
			Value: certBag{ID: oidX509Certificate, Value: c.der},
			Attributes: []attribute{
				{ID: oidFriendlyName, Values: []asn1.RawValue{bmpString(alias(cert.Subject, c.sum[:]))}},
				{ID: oidTrustedKeyUsage, Values: []asn1.RawValue{{FullBytes: usage}}},
			},
		})
	}
	safeContents, err := asn1.Marshal(bags)
	if err != nil {
		return nil, fmt.Errorf("trust: encode trust store: %w", err)
	}
	authSafe, err := asn1.Marshal([]contentInfo{{Type: oidData, Content: safeContents}})
	if err != nil {
		return nil, fmt.Errorf("trust: encode trust store: %w", err)
	}
	out, err := asn1.Marshal(pfx{Version: 3, AuthSafe: contentInfo{Type: oidData, Content: authSafe}})
	if err != nil {
		return nil, fmt.Errorf("trust: encode trust store: %w", err)
	}
	return out, nil
}

// alias names an entry. Java refers to entries by name and ignores its case, so
// the name ends in part of the fingerprint.
func alias(subject pkix.Name, sum []byte) string {
	name := subject.CommonName
	if name == "" && len(subject.Organization) > 0 {
		name = subject.Organization[0]
	}
	if r := []rune(name); len(r) > 64 {
		name = string(r[:64])
	}
	return name + " [" + hex.EncodeToString(sum[:16]) + "]"
}

// bmpString encodes s as an ASN.1 BMPString, which encoding/asn1 cannot write.
func bmpString(s string) asn1.RawValue {
	var out []byte
	for _, u := range utf16.Encode([]rune(s)) {
		out = binary.BigEndian.AppendUint16(out, u)
	}
	return asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagBMPString, Bytes: out}
}
