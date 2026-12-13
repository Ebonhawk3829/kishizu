package grab

import (
	"testing"

	"github.com/Ebonhawk3829/kishizu/internal/store"
)

func TestByReleaseTitle(t *testing.T) {
	in := map[int]*store.Episode{
		12: {Number: 12, ReleaseTitle: "[Doomdos] - Tensei Kizoku, Kantei Skill de Nariagaru - S03E12 [1080p BILIBILI INTERNATIONAL WEB-DL]"},
		3:  {Number: 3, ReleaseTitle: "Tougen Anki S02E03 Purpose 1080p NF WEB-DL DUAL AAC2.0 H.264-VARYG"},
	}
	if n, ok := byReleaseTitle("/s/[Doomdos] - Tensei Kizoku, Kantei Skill de Nariagaru - S03E12 [1080p BILIBILI INTERNATIONAL WEB-DL].mkv", in); !ok || n != 12 {
		t.Errorf("got %d %v", n, ok)
	}
	if n, ok := byReleaseTitle("/s/Tougen Anki S02E03 Purpose 1080p NF WEB-DL DUAL AAC2.0 H.264-VARYG.mkv", in); !ok || n != 3 {
		t.Errorf("got %d %v", n, ok)
	}
	if _, ok := byReleaseTitle("/s/something else.mkv", in); ok {
		t.Error("matched an unrelated file")
	}
}
