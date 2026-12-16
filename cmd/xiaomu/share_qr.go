package main

import (
	"errors"
	"image"
	"image/color"
)

// Minimal ISO/IEC 18004 QR Code encoder (Byte mode, error correction level M,
// versions 1–10). Keeps share-card generation zero-dependency and offline.

var (
	qrGFExp [512]byte
	qrGFLog [256]byte
)

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		qrGFExp[i] = byte(x)
		qrGFLog[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11d
		}
	}
	for i := 255; i < 512; i++ {
		qrGFExp[i] = qrGFExp[i-255]
	}
}

func qrGFMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return qrGFExp[int(qrGFLog[a])+int(qrGFLog[b])]
}

func qrRSRemainder(data []byte, ecLen int) []byte {
	poly := []byte{1}
	for i := 0; i < ecLen; i++ {
		next := make([]byte, len(poly)+1)
		factor := qrGFExp[i]
		for j, coeff := range poly {
			next[j] ^= coeff
			next[j+1] ^= qrGFMul(coeff, factor)
		}
		poly = next
	}
	rem := make([]byte, ecLen)
	for _, b := range data {
		factor := b ^ rem[0]
		copy(rem, rem[1:])
		rem[ecLen-1] = 0
		if factor != 0 {
			for j := 0; j < ecLen; j++ {
				rem[j] ^= qrGFMul(poly[j+1], factor)
			}
		}
	}
	return rem
}

type qrVersionM struct {
	ecPerBlock int
	g1Blocks   int
	g1Data     int
	g2Blocks   int
	g2Data     int
	aligns     []int
}

var qrVersionsM = [11]qrVersionM{
	1:  {10, 1, 16, 0, 0, nil},
	2:  {16, 1, 28, 0, 0, []int{6, 18}},
	3:  {26, 1, 44, 0, 0, []int{6, 22}},
	4:  {18, 2, 32, 0, 0, []int{6, 26}},
	5:  {24, 2, 43, 0, 0, []int{6, 30}},
	6:  {16, 4, 27, 0, 0, []int{6, 34}},
	7:  {18, 4, 31, 0, 0, []int{6, 22, 38}},
	8:  {22, 2, 38, 2, 39, []int{6, 24, 42}},
	9:  {22, 3, 36, 2, 37, []int{6, 26, 46}},
	10: {26, 4, 43, 1, 44, []int{6, 28, 50}},
}

func qrBCHFormat(data5 int) int {
	d := data5 << 10
	for i := 4; i >= 0; i-- {
		if (d>>(i+10))&1 != 0 {
			d ^= 0x537 << i
		}
	}
	return ((data5 << 10) | d) ^ 0x5412
}

func qrBCHVersion(ver int) int {
	d := ver << 12
	for i := 5; i >= 0; i-- {
		if (d>>(i+12))&1 != 0 {
			d ^= 0x1f25 << i
		}
	}
	return (ver << 12) | d
}

// encodeQR encodes text into a square boolean matrix (true = dark module).
func encodeQR(text string) ([][]bool, error) {
	payload := []byte(text)
	if len(payload) == 0 {
		return nil, errors.New("二维码内容为空")
	}

	ver := 0
	for v := 1; v <= 10; v++ {
		spec := qrVersionsM[v]
		dataCap := spec.g1Blocks*spec.g1Data + spec.g2Blocks*spec.g2Data
		countBits := 8
		if v >= 10 {
			countBits = 16
		}
		if 4+countBits+len(payload)*8 <= dataCap*8 {
			ver = v
			break
		}
	}
	if ver == 0 {
		return nil, errors.New("二维码链接过长")
	}

	spec := qrVersionsM[ver]
	dataCap := spec.g1Blocks*spec.g1Data + spec.g2Blocks*spec.g2Data
	countBits := 8
	if ver >= 10 {
		countBits = 16
	}

	bits := make([]byte, 0, dataCap*8)
	pushBits := func(val, n int) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, byte((val>>i)&1))
		}
	}
	pushBits(0b0100, 4) // Byte mode
	pushBits(len(payload), countBits)
	for _, b := range payload {
		pushBits(int(b), 8)
	}
	term := min(4, dataCap*8-len(bits))
	for i := 0; i < term; i++ {
		bits = append(bits, 0)
	}
	for len(bits)%8 != 0 {
		bits = append(bits, 0)
	}

	dataCW := make([]byte, 0, dataCap)
	for i := 0; i < len(bits); i += 8 {
		var b byte
		for j := 0; j < 8; j++ {
			b = (b << 1) | bits[i+j]
		}
		dataCW = append(dataCW, b)
	}
	padBytes := [2]byte{0xec, 0x11}
	for i := 0; len(dataCW) < dataCap; i++ {
		dataCW = append(dataCW, padBytes[i&1])
	}

	blocks := make([][]byte, 0, spec.g1Blocks+spec.g2Blocks)
	ecs := make([][]byte, 0, spec.g1Blocks+spec.g2Blocks)
	off := 0
	for i := 0; i < spec.g1Blocks; i++ {
		blk := dataCW[off : off+spec.g1Data]
		off += spec.g1Data
		blocks = append(blocks, blk)
		ecs = append(ecs, qrRSRemainder(blk, spec.ecPerBlock))
	}
	for i := 0; i < spec.g2Blocks; i++ {
		blk := dataCW[off : off+spec.g2Data]
		off += spec.g2Data
		blocks = append(blocks, blk)
		ecs = append(ecs, qrRSRemainder(blk, spec.ecPerBlock))
	}

	finalCW := make([]byte, 0, dataCap+(spec.g1Blocks+spec.g2Blocks)*spec.ecPerBlock)
	maxDataLen := max(spec.g1Data, spec.g2Data)
	for i := 0; i < maxDataLen; i++ {
		for _, blk := range blocks {
			if i < len(blk) {
				finalCW = append(finalCW, blk[i])
			}
		}
	}
	for i := 0; i < spec.ecPerBlock; i++ {
		for _, ec := range ecs {
			finalCW = append(finalCW, ec[i])
		}
	}

	size := ver*4 + 17
	modules := make([][]bool, size)
	isFunc := make([][]bool, size)
	for r := 0; r < size; r++ {
		modules[r] = make([]bool, size)
		isFunc[r] = make([]bool, size)
	}
	setFunc := func(r, c int, dark bool) {
		if r >= 0 && r < size && c >= 0 && c < size {
			modules[r][c] = dark
			isFunc[r][c] = true
		}
	}

	drawFinder := func(r0, c0 int) {
		for dr := -1; dr <= 7; dr++ {
			for dc := -1; dc <= 7; dc++ {
				r, c := r0+dr, c0+dc
				if r < 0 || r >= size || c < 0 || c >= size {
					continue
				}
				dark := dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6 &&
					(dr == 0 || dr == 6 || dc == 0 || dc == 6 || (dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4))
				setFunc(r, c, dark)
			}
		}
	}
	drawFinder(0, 0)
	drawFinder(0, size-7)
	drawFinder(size-7, 0)

	for i, r := range spec.aligns {
		for j, c := range spec.aligns {
			last := len(spec.aligns) - 1
			if (i == 0 && j == 0) || (i == 0 && j == last) || (i == last && j == 0) {
				continue
			}
			for dr := -2; dr <= 2; dr++ {
				for dc := -2; dc <= 2; dc++ {
					ad, ac := dr, dc
					if ad < 0 {
						ad = -ad
					}
					if ac < 0 {
						ac = -ac
					}
					setFunc(r+dr, c+dc, max(ad, ac) != 1)
				}
			}
		}
	}

	for i := 8; i < size-8; i++ {
		if !isFunc[6][i] {
			setFunc(6, i, i%2 == 0)
		}
		if !isFunc[i][6] {
			setFunc(i, 6, i%2 == 0)
		}
	}

	setFunc(size-8, 8, true)
	for i := 0; i < 9; i++ {
		if i != 6 {
			if !isFunc[8][i] {
				setFunc(8, i, false)
			}
			if !isFunc[i][8] {
				setFunc(i, 8, false)
			}
		}
	}
	for i := 0; i < 8; i++ {
		setFunc(8, size-1-i, false)
		if i < 7 {
			setFunc(size-1-i, 8, false)
		}
	}

	if ver >= 7 {
		vBits := qrBCHVersion(ver)
		for i := 0; i < 18; i++ {
			bit := (vBits>>i)&1 != 0
			a, b := i/3, size-11+(i%3)
			setFunc(a, b, bit)
			setFunc(b, a, bit)
		}
	}

	allBits := make([]bool, 0, len(finalCW)*8)
	for _, cw := range finalCW {
		for i := 7; i >= 0; i-- {
			allBits = append(allBits, (cw>>i)&1 != 0)
		}
	}
	bitIdx := 0
	for right := size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		upward := ((size-1-right)/2)%2 == 0
		for step := 0; step < size; step++ {
			r := step
			if upward {
				r = size - 1 - step
			}
			for dx := 0; dx < 2; dx++ {
				c := right - dx
				if !isFunc[r][c] {
					if bitIdx < len(allBits) {
						modules[r][c] = allBits[bitIdx]
						bitIdx++
					} else {
						modules[r][c] = false
					}
				}
			}
		}
	}

	maskPred := [8]func(r, c int) bool{
		func(r, c int) bool { return (r+c)%2 == 0 },
		func(r, c int) bool { return r%2 == 0 },
		func(r, c int) bool { return c%3 == 0 },
		func(r, c int) bool { return (r+c)%3 == 0 },
		func(r, c int) bool { return (r/2+c/3)%2 == 0 },
		func(r, c int) bool { return (r*c)%2+(r*c)%3 == 0 },
		func(r, c int) bool { return ((r*c)%2+(r*c)%3)%2 == 0 },
		func(r, c int) bool { return ((r+c)%2+(r*c)%3)%2 == 0 },
	}

	applyFormat := func(grid [][]bool, maskID int) {
		// Error correction level M = 00
		fmtBits := qrBCHFormat((0b00 << 3) | maskID)
		for i := 0; i <= 5; i++ {
			grid[8][i] = (fmtBits>>(14-i))&1 != 0
		}
		grid[8][7] = (fmtBits>>8)&1 != 0
		grid[8][8] = (fmtBits>>7)&1 != 0
		grid[7][8] = (fmtBits>>6)&1 != 0
		for i := 9; i < 15; i++ {
			grid[14-i][8] = (fmtBits>>(14-i))&1 != 0
		}
		for i := 0; i < 8; i++ {
			grid[8][size-1-i] = (fmtBits>>i)&1 != 0
		}
		for i := 0; i < 7; i++ {
			grid[size-1-i][8] = (fmtBits>>(14-i))&1 != 0
		}
		grid[size-8][8] = true
	}

	scoreGrid := func(grid [][]bool) int {
		pen := 0
		dark := 0
		for r := 0; r < size; r++ {
			run := 1
			for c := 0; c < size; c++ {
				if grid[r][c] {
					dark++
				}
				if c > 0 {
					if grid[r][c] == grid[r][c-1] {
						run++
						if run == 5 {
							pen += 3
						} else if run > 5 {
							pen++
						}
					} else {
						run = 1
					}
				}
				if r < size-1 && c < size-1 &&
					grid[r][c] == grid[r][c+1] &&
					grid[r][c] == grid[r+1][c] &&
					grid[r][c] == grid[r+1][c+1] {
					pen += 3
				}
			}
		}
		for c := 0; c < size; c++ {
			run := 1
			for r := 1; r < size; r++ {
				if grid[r][c] == grid[r-1][c] {
					run++
					if run == 5 {
						pen += 3
					} else if run > 5 {
						pen++
					}
				} else {
					run = 1
				}
			}
		}
		diff := dark*100/(size*size) - 50
		if diff < 0 {
			diff = -diff
		}
		pen += (diff / 5) * 10
		return pen
	}

	var best [][]bool
	bestScore := int(^uint(0) >> 1)
	for m := 0; m < 8; m++ {
		cand := make([][]bool, size)
		for r := 0; r < size; r++ {
			row := make([]bool, size)
			copy(row, modules[r])
			for c := 0; c < size; c++ {
				if !isFunc[r][c] && maskPred[m](r, c) {
					row[c] = !row[c]
				}
			}
			cand[r] = row
		}
		applyFormat(cand, m)
		if sc := scoreGrid(cand); sc < bestScore {
			bestScore = sc
			best = cand
		}
	}
	return best, nil
}

// renderQRImage renders text into a crisp integer-scaled RGBA QR code with a
// quiet-zone margin so phone cameras and chat clients decode it reliably.
func renderQRImage(text string, targetPx int, quietModules int, fg, bg color.RGBA) (*image.RGBA, error) {
	grid, err := encodeQR(text)
	if err != nil {
		return nil, err
	}
	n := len(grid)
	if quietModules < 1 {
		quietModules = 1
	}
	total := n + quietModules*2
	scale := max(2, targetPx/total)
	px := total * scale
	img := image.NewRGBA(image.Rect(0, 0, px, px))
	for y := 0; y < px; y++ {
		row := img.Pix[y*img.Stride : y*img.Stride+px*4]
		for x := 0; x < px; x++ {
			i := x * 4
			row[i], row[i+1], row[i+2], row[i+3] = bg.R, bg.G, bg.B, bg.A
		}
	}
	for r := 0; r < n; r++ {
		for c := 0; c < n; c++ {
			if !grid[r][c] {
				continue
			}
			x0, y0 := (c+quietModules)*scale, (r+quietModules)*scale
			for dy := 0; dy < scale; dy++ {
				row := img.Pix[(y0+dy)*img.Stride:]
				for dx := 0; dx < scale; dx++ {
					i := (x0 + dx) * 4
					row[i], row[i+1], row[i+2], row[i+3] = fg.R, fg.G, fg.B, fg.A
				}
			}
		}
	}
	return img, nil
}
