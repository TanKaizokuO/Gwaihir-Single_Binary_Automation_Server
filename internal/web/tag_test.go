package web

import "testing"

func TestTagShowsOnlyAChosenColour(t *testing.T) {
	for bg, want := range map[string]string{
		"":              "",
		"#5BC0DE":       "", // what Huginn gives to all
		"#5bc0de":       "",
		"#3d8b6e":       "#3d8b6e",
		"#fff":          "#fff",
		"red":           "",
		"#12":           "",
		"#fff\" x=\"1":  "",
		"url(//x.test)": "",
	} {
		if got := tagOf("Jobs", Colours{Bg: bg}); got.Name != "Jobs" || got.Colour != want {
			t.Errorf("%q gave %+v, not %q", bg, got, want)
		}
	}
}
