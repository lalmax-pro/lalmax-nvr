// Adapted for decoder checkpoints from github.com/M45-Software/go-g726 v0.0.8.
// Apache-2.0; package renamed, encoder entry points removed.
package predictor

type bits5Params struct {
	quantizerThresholds [15]int
	reconstructTable    [32]int
	scaleTable          [32]int
	stationarityTable   [32]int
}

var params5 bits5Params

func init() {
	params5.quantizerThresholds = [15]int{-122, -16, 68, 139, 198, 250, 298, 339,
		377, 412, 444, 474, 501, 527, 552}
	/* Maps 5-bit sample codes to reconstructed scale factor normalized log values. */
	params5.reconstructTable = [32]int{-32768, -66, 28, 104, 169, 224, 274, 318,
		358, 395, 429, 459, 488, 514, 539, 566,
		566, 539, 514, 488, 459, 429, 395, 358,
		318, 274, 224, 169, 104, 28, -66, -32768}

	/* Maps 5-bit sample codes to scale-factor multiplier log values. */
	params5.scaleTable = [32]int{448, 448, 768, 1248, 1280, 1312, 1856, 3200,
		4512, 5728, 7008, 8960, 11456, 14080, 16928, 22272,
		22272, 16928, 14080, 11456, 8960, 7008, 5728, 4512,
		3200, 1856, 1312, 1280, 1248, 768, 448, 448}

	/*
	 * Maps 5-bit sample codes to values whose long and short
	 * term averages are computed and then compared to give an indication
	 * how stationary (steady state) the signal is.
	 */
	params5.stationarityTable = [32]int{0, 0, 0, 0, 0, 0x200, 0x200, 0x200,
		0x200, 0x200, 0x400, 0x600, 0x800, 0xA00, 0xC00, 0xC00,
		0xC00, 0xC00, 0xA00, 0x800, 0x600, 0x400, 0x200, 0x200,
		0x200, 0x200, 0x200, 0, 0, 0, 0, 0}

}

func (state_ptr *codecState) decodeBits5(i int) int {
	var (
		sezi  int
		sez   int
		sei   int
		se    int
		y     int
		dq    int
		sr    int
		dqsez int
	)

	i &= 0x1f /* mask to get proper bits */
	sezi = state_ptr.predictor_zero()
	sez = sezi >> 1
	sei = sezi + state_ptr.predictor_pole()
	se = sei >> 1 /* se = estimated signal */

	y = state_ptr.step_size()                                     /* adaptive quantizer step size */
	dq = reconstruct(i&0x10, int(params5.reconstructTable[i]), y) /* estimation diff. */

	sr = int(int16(se + signedReconstructDelta(dq, 0x7FFF))) /* reconst. signal */

	dqsez = sr - se + sez /* pole prediction diff. */

	state_ptr.update(5, y, int(params5.scaleTable[i]), int(params5.stationarityTable[i]), dq, sr, dqsez)

	return clampPCM16(sr << 2) /* sr was of 14-bit dynamic range */
}
