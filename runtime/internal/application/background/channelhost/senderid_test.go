package channelhost

import (
	"testing"

	"github.com/tidert/tidert/runtime/pkg/channel"
)

func TestAPhoneNumberIsWrittenAsThePlatformDoes(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"+33 6 12 34 56 78": "33612345678", "0033 6.12.34.56.78": "33612345678", "33612345678": "33612345678",
		"+44 (7700) 900-123": "447700900123", "US.13491208655302741918": "US.13491208655302741918",
		"06 12 34 56 78": "", "+0612345678": "", "123": "", "": "",
	} {
		got, err := senderID(channel.SenderPhone, in)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v; want %q", in, got, err, want)
		}
	}
	if got, err := senderID("", " 06 12 "); got != "06 12" || err != nil {
		t.Errorf("a channel with other ids: %q, %v", got, err)
	}
}
