package opendart

import "testing"

func FuzzNormalizeXMLToText(f *testing.F) {
	for _, seed := range [][]byte{
		[]byte("<?xml version=\"1.0\" encoding=\"euc-kr\"?><DOCUMENT><TABLE><TR><TD>보통주</TD><TD>1,000</TD></TR></TABLE></DOCUMENT>"),
		[]byte("<TABLE><TR><TD>a</TD>\n<TD>b</TD></TR><TR><TD COLSPAN=2>c</TD></TR></TABLE>"),
		{0xb0, 0xa1, 0x3c, 0x54, 0x44, 0x3e, 0xff, 0xfe},
		{},
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		first := NormalizeXMLToText(raw)
		if second := NormalizeXMLToText(raw); first != second {
			t.Fatalf("NormalizeXMLToText is not deterministic for %q", raw)
		}
	})
}
