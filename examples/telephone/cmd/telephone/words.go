package main

import (
	"fmt"

	"github.com/lowaa/go-statechart/examples/telephone"
)

var toneWords = map[telephone.ToneKind]string{
	telephone.ToneDial:     "~ dial tone ~",
	telephone.ToneRingBack: "brrr... brrr... (ring-back: it is ringing at the far end)",
	telephone.ToneBusy:     "beep beep beep (busy)",
	telephone.ToneWarble:   "WAAH-OOH WAAH-OOH (the receiver has been off the hook too long)",
	telephone.ToneSilence:  "(silence)",
}

// words renders what the phone asks for in old-school terms.
func words(e telephone.Effect) string {
	switch e := e.(type) {
	case telephone.Tone:
		return toneWords[e.Kind]
	case telephone.Bell:
		if e.On {
			return "brrring brrring"
		}
		return "(the bell stops)"
	case telephone.Route:
		return fmt.Sprintf("(exchange: looking for %s)", e.Number)
	case telephone.Connect:
		return "(line open: you may speak)"
	case telephone.Disconnect:
		return "(line closed)"
	case telephone.Announce:
		return "a recorded voice says: " + e.Message
	case telephone.StartTimer:
		return fmt.Sprintf("(timer set: %v)", e.After)
	case telephone.StopTimer:
		return "(timer cancelled)"
	}
	return fmt.Sprintf("(?? %T)", e)
}
