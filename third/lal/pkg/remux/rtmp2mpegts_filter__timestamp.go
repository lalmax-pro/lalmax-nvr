// Copyright 2023, Chef.  All rights reserved.
// https://github.com/q191201771/lal
//
// Use of this source code is governed by a MIT-style license
// that can be found in the License file.
//
// Author: Chef (191201771@qq.com)

package remux

import (
	"github.com/q191201771/lal/pkg/audiopipe"
	"github.com/q191201771/lal/pkg/mpegts"
)

// Rtmp2MpegtsTimestampFilter
//
// (1). 通过dts和cts计算pts。
// (2). 将数据包中的时间戳转换为从零开始的时间戳。
//
// Audio and video use one epoch. The cached audio PES can arrive after a
// later video frame. Extend the 32-bit input millisecond clock across wrap.
type Rtmp2MpegtsTimestampFilter struct {
	timeline        audiopipe.Timeline
	originRemainder int64
	started         bool
}

func (f *Rtmp2MpegtsTimestampFilter) Init(_ string) {
	*f = Rtmp2MpegtsTimestampFilter{}
}

func (f *Rtmp2MpegtsTimestampFilter) Do(frame *mpegts.Frame) {
	// Preserve fractional milliseconds in the 90 kHz PES clock.
	remainder := int64(frame.Dts % 90)
	if !f.started {
		f.originRemainder = remainder
		f.started = true
	}
	elapsed := f.timeline.Relative(uint32(frame.Dts / 90))
	dts := audiopipe.Ticks(elapsed, 90000) + remainder - f.originRemainder
	frame.Dts = uint64(max(dts, 0))
	frame.Pts = uint64(max(dts+90*int64(int32(frame.Cts<<8)>>8), 0))
}
