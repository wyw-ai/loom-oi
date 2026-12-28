package main

import "errors"

// Synthetic, independent scenes. The scene selector belongs to the test
// operator. Neither it nor the layout, palette or input map enters a frame.
type discoveryStage struct {
	x, y, gx, gy, tick int
	trial              bool
}

func (d *device) configureDiscovery(scene string) error {
	if d.mode != "sandbox-discovery" {
		if scene != "" {
			return errors.New("sandbox_scene requires sandbox-discovery")
		}
		return nil
	}
	switch scene {
	case "lesson-one":
		d.initialDiscovery = discoveryStage{x: -3, y: -1, gx: 2, gy: 1}
	case "lesson-two":
		d.initialDiscovery = discoveryStage{x: 3, y: 1, gx: -2, gy: -1}
	case "", "trial-one":
		d.initialDiscovery = discoveryStage{x: -2, y: 1, gx: 3, gy: -1, trial: true}
	case "trial-two":
		d.initialDiscovery = discoveryStage{x: 2, y: -1, gx: -3, gy: 1, trial: true}
	default:
		return errors.New("unknown sandbox_scene")
	}
	return nil
}

func (s *discoveryStage) advance(key string) bool {
	// Deliberately unlike ordinary directional bindings.
	switch key {
	case "w":
		s.x = min(3, s.x+1)
	case "s":
		s.x = max(-3, s.x-1)
	case "a":
		s.y = max(-2, s.y-1)
	case "d":
		s.y = min(2, s.y+1)
	default:
		return false
	}
	return true
}

func (s *discoveryStage) sample() [][]int {
	s.tick++
	t := s.tick
	width, height, background := 64, 40, 11
	scale := 1 + (t/4)%2
	if s.trial {
		width, height, background = 82, 54, 36
		scale = 1 + (t/3)%2
	}
	screen := make([][]int, height)
	for y := range screen {
		screen[y] = make([]int, width)
		for x := range screen[y] {
			screen[y][x] = background + (x*y+2*y+t)%13
		}
	}
	paint := func(x, y int, shade [4]int) {
		left := width/2 - 2 + x*4*scale + t%5 - 2
		top := height/2 - 2 + y*4*scale + t%3 - 1
		for j := 0; j < 2*scale; j++ {
			for i := 0; i < 2*scale; i++ {
				screen[top+j][left+i] = shade[j/scale*2+i/scale] + (left+top+i+j+t)%5 - 2
			}
		}
	}
	// Similar total brightness is a poor identifier. The two trial views
	// include an unfamiliar patch, dropped visibility and a temporary twin.
	paint(-2, -2, [4]int{185, 133, 161, 211})
	paint(0, 2, [4]int{203, 142, 193, 166})
	paint(2, -2, [4]int{147, 219, 201, 157})
	goal := [4]int{211, 161, 133, 185}
	if s.trial {
		paint(0, -2, [4]int{212, 132, 166, 186})
		if t == 6 || t == 7 {
			paint(0, 0, goal)
		}
		if t == 16 {
			s.gy = 0
		}
	}
	if !s.trial || (t != 4 && t != 5) {
		paint(s.gx, s.gy, goal)
	}
	paint(s.x, s.y, [4]int{109, 193, 222, 124})
	return screen
}
