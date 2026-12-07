package main

import (
	"log"
	"time"

	"q2-audiobookshelf/internal/q2spot"
)

// The Q2's Audiobookshelf page (Q2SPOT/1, q2-pod's patch/addon.c, as q2-podcasts draws its page).
// The skeleton serves the protocol's floor: `caps`, which the browser asks once after the base
// level to learn the ops the app answers; `menu`, which the Streaming row's press opens (the base
// level, the app's name as its title); and `stop`, which the Stop row sends. Every other op gets
// an immediate error reply, never silence. A row's kind says what a press does; the skeleton has
// only `info` rows, which do nothing.
//
// Sections, sign-in and downloads arrive with later changes.

func info(title, sub string) q2spot.Row { return q2spot.Row{Kind: "info", Title: title, Subtitle: sub} }

func (a *app) device(req q2spot.Request) q2spot.Reply {
	a.touch()
	log.Printf("op %s", req.Op)
	ok := func(msg string) q2spot.Reply { return q2spot.Reply{Message: msg} }
	switch req.Op {
	case "caps":
		var rows []q2spot.Row
		for _, op := range []string{"menu", "stop"} {
			rows = append(rows, q2spot.Row{Kind: "op", URI: op})
		}
		return q2spot.Reply{Message: version, Rows: rows}
	case "menu":
		return a.menu()
	case "stop":
		go func() { time.Sleep(300 * time.Millisecond); a.shutdown() }() // the reply first
		return ok("Audiobookshelf off")
	}
	return q2spot.Fail(q2spot.Unsupported, "Update Audiobookshelf on the card")
}

// menu is the skeleton's one static page. The firmware titles the page with the app's name; the
// rows say what the app is and what is still to come.
func (a *app) menu() q2spot.Reply {
	return q2spot.Reply{Rows: []q2spot.Row{
		info(version[len("q2-v"):], "An Audiobookshelf client, early build"),
		info("Nothing to browse yet", "Sign-in and your library arrive next"),
	}}
}
