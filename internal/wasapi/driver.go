// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build windows

package wasapi

import (
	"fmt"
	"unsafe"
)

// Driver owns one event-driven shared WASAPI stream.
type Driver struct {
	worker
}

// Open initializes the default playback device on a dedicated OS thread.
func (d *Driver) Open(sampleRate, channels, bufferSizeMs int) error {
	return d.open(&device{}, sampleRate, channels, bufferSizeMs)
}

type device struct {
	initialized          bool
	sampleRate, channels int
	enumerator           *iMMDeviceEnumerator
	device               *iMMDevice
	client               *iAudioClient
	render               *iAudioRenderClient
	event                uintptr
	bufferFrames         uint32
}

func (d *device) open(rate, channels int) (uint32, error) {
	d.sampleRate, d.channels = rate, channels
	if err := coInitializeEx(coinitMultithreaded); err != nil {
		return 0, fmt.Errorf("wasapi: %w", err)
	}
	d.initialized = true
	if err := d.initCOM(); err != nil {
		return 0, err
	}
	return d.bufferFrames, nil
}

func (d *device) initCOM() error {
	// Device enumerator.
	obj, err := coCreateInstance(&clsidMMDeviceEnumerator, &iidIMMDeviceEnumerator)
	if err != nil {
		return fmt.Errorf("wasapi: %w", err)
	}
	d.enumerator = (*iMMDeviceEnumerator)(obj)

	// Default playback device.
	d.device, err = d.enumerator.GetDefaultAudioEndpoint(eRender, eConsole)
	if err != nil {
		return fmt.Errorf("wasapi: %w", err)
	}

	// IAudioClient.
	d.client, err = d.device.Activate(&iidIAudioClient, clsctxAll)
	if err != nil {
		return fmt.Errorf("wasapi: %w", err)
	}

	// Request float32 PCM format with AUTOCONVERTPCM. This tells WASAPI
	// to accept our format and do sample rate / format conversion internally
	// if the hardware uses a different native format. This fixes
	// AUDCLNT_E_UNSUPPORTED_FORMAT (0x88890008) on devices that do not
	// natively support IEEE float at the requested sample rate.
	format := waveFormatEx{
		FormatTag:      3, // WAVE_FORMAT_IEEE_FLOAT
		Channels:       uint16(d.channels),
		SamplesPerSec:  uint32(d.sampleRate),
		BitsPerSample:  32,
		BlockAlign:     uint16(d.channels) * 4,
		AvgBytesPerSec: uint32(d.sampleRate) * uint32(d.channels) * 4,
		CbSize:         0,
	}

	// The engine chooses the shared event-driven buffer and period.
	streamFlags := uint32(audclntStreamflagsEventcallback |
		audclntStreamflagsAutoconvertpcm |
		audclntStreamflagsSrcDefaultQuality)

	err = d.client.Initialize(
		audclntSharemodeShared,
		streamFlags,
		0,
		0, // periodicity (must be 0 for shared mode)
		&format,
	)
	if err != nil {
		return fmt.Errorf("wasapi: %w", err)
	}

	// Actual buffer size (may differ from requested).
	d.bufferFrames, err = d.client.GetBufferSize()
	if err != nil {
		return fmt.Errorf("wasapi: %w", err)
	}

	// Event handle for buffer-ready notifications.
	d.event, err = createEvent()
	if err != nil {
		return fmt.Errorf("wasapi: %w", err)
	}
	if err := d.client.SetEventHandle(d.event); err != nil {
		return fmt.Errorf("wasapi: %w", err)
	}

	// Render client for writing PCM data.
	svc, err := d.client.GetService(&iidIAudioRenderClient)
	if err != nil {
		return fmt.Errorf("wasapi: %w", err)
	}
	d.render = (*iAudioRenderClient)(svc)

	return nil
}

func (d *device) start() error             { return d.client.Start() }
func (d *device) stop() error              { return d.client.Stop() }
func (d *device) padding() (uint32, error) { return d.client.GetCurrentPadding() }
func (d *device) wait() error              { return waitForSingleObject(d.event, 20) }

func (d *device) write(samples []float32) error {
	frames := uint32(len(samples) / d.channels)
	data, err := d.render.GetBuffer(frames)
	if err != nil {
		return err
	}
	copy(unsafe.Slice((*float32)(data), len(samples)), samples)
	return d.render.ReleaseBuffer(frames, 0)
}

func (d *device) close() error {
	if d.render != nil {
		d.render.Release()
		d.render = nil
	}
	if d.client != nil {
		d.client.Release()
		d.client = nil
	}
	if d.device != nil {
		d.device.Release()
		d.device = nil
	}
	if d.enumerator != nil {
		d.enumerator.Release()
		d.enumerator = nil
	}
	var err error
	if d.event != 0 {
		err = closeHandle(d.event)
	}
	if d.initialized {
		coUninitialize()
	}
	return err
}
