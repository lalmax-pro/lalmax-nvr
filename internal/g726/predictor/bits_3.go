// Adapted for decoder checkpoints from github.com/M45-Software/go-g726 v0.0.8.
// Apache-2.0; package renamed, encoder entry points removed.
package predictor

type bits3Params struct {
	quantizerThresholds [3]int
	reconstructTable    [8]int
	scaleTable          [8]int
	stationarityTable   [8]int
}

var params3 bits3Params

func init() {
	params3.quantizerThresholds = [3]int{7, 217, 330}

	/* Maps 3-bit sample codes to reconstructed scale factor normalized log values. */
	params3.reconstructTable = [8]int{-32768, 135, 273, 373, 373, 273, 135, -32768}

	/* Maps 3-bit sample codes to scale-factor multiplier log values. */
	params3.scaleTable = [8]int{-128, 960, 4384, 18624, 18624, 4384, 960, -128}

	/*
	 * Maps 3-bit sample codes to values whose long and short
	 * term averages are computed and then compared to give an indication
	 * how stationary (steady state) the signal is.
	 */
	params3.stationarityTable = [8]int{0, 0x200, 0x400, 0xE00, 0xE00, 0x400, 0x200, 0}
}

func (state_ptr *codecState) decodeBits3(i int) int {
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

	i &= 0x07 /* mask to get proper bits */
	sezi = state_ptr.predictor_zero()
	sez = sezi >> 1
	sei = sezi + state_ptr.predictor_pole()
	se = sei >> 1 /* se = estimated signal */

	y = state_ptr.step_size()                                     /* adaptive quantizer step size */
	dq = reconstruct(i&0x04, int(params3.reconstructTable[i]), y) /* unquantize pred diff */

	sr = int(int16(se + signedReconstructDelta(dq, 0x3FFF))) /* reconst. signal */

	dqsez = sr - se + sez /* pole prediction diff. */

	state_ptr.update(3, y, int(params3.scaleTable[i]), int(params3.stationarityTable[i]), dq, sr, dqsez)

	return clampPCM16(sr << 2) /* sr was of 14-bit dynamic range */
}
