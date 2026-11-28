package main

import (
	"fmt"
	"os"
	"time"

	"runlite/internal/jdwp"
)

func main() {
	addr := "127.0.0.1:43998"
	if len(os.Args) > 1 {
		addr = os.Args[1]
	}
	line := 3
	if len(os.Args) > 2 {
		fmt.Sscanf(os.Args[2], "%d", &line)
	}
	c, err := jdwp.Dial(addr, 3*time.Second)
	fmt.Println("dial:", err)
	if err != nil {
		os.Exit(1)
	}
	defer c.Close()
	bp, err := c.SetBreakpoint("LDemo;", line)
	fmt.Printf("bp: %+v err=%v\n", bp, err)
	fmt.Println("resume:", c.Resume())
	deadline := time.After(10 * time.Second)
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case st := <-c.Stops():
			fmt.Printf("stop: %+v\n", st)
			frames, err := c.Frames(st.Thread)
			fmt.Printf("frames: %+v err=%v\n", frames, err)
			vars, err := c.Locals(st.Thread, 0)
			fmt.Printf("vars: %+v err=%v\n", vars, err)
			fmt.Println("resume:", c.Resume())
			return
		case <-tick.C:
			fmt.Printf("bps: %+v last=%+v\n", c.Breakpoints(), c.LastStop())
		case <-deadline:
			fmt.Println("no stop")
			return
		}
	}
}
