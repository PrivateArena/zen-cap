package main

import (
	"fmt"
	"image"

	"autodsl"
)

// template_hint.go says, at the moment an interactive crop is saved, the two things that
// decide whether it will ever match — because that is the last moment anybody can still
// fix them, and neither is visible in the picture on screen.
//
// A crop can be too small to carry a picture at all (autodsl.MinTemplateWidth, the same
// number the lint's scale_too_small chip uses: below it the matcher scores average colour
// and a threshold means nothing), and it belongs to a size nobody wrote down. The second
// is why `template-check` measures rather than guesses.
//
// It deliberately prints no `scale_ref:` value: the frame a *run* captures is not
// necessarily the frame this crop came from — a hotkey grab on a 560 px virtual screen
// becomes a 464 px window-scoped capture in the bot — and a number that is only sometimes
// the right conversion is worse than the command that always measures it.

func templateHint(path string, img image.Image) {
	b := img.Bounds()
	if b.Dx() < autodsl.MinTemplateWidth {
		fmt.Printf("WARNING: this crop is %dx%d. Below %d px wide it carries colour but no picture: a matcher cannot tell it from any patch of the same shade, and no threshold is trustworthy on it. Cut the whole label, text included.\n",
			b.Dx(), b.Dy(), autodsl.MinTemplateWidth)
	}
	fmt.Printf("Template? Measure it against the frame a run will capture:\n"+
		"  zen-cap template-check %s --display <display> --class <class| --window 0xID>\n"+
		"— and write `auto_scale: true` on the step if the crop's original size is unknown.\n", path)
}
