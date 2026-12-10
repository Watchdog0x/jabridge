package firmware

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"
	"time"
)

// Independent wire peer. No production encoder, CRC or reply parser creates
// its answers. These fixtures model the documented update path, not the CPU.
type sitelTestDevice struct {
	sectorSize, writeSize                                          uint32
	infoVersionZero                                                bool
	bootDescriptor                                                 []byte
	bootLayout                                                     *sitelHIDLayout
	ota                                                            bool
	applicationMode                                                bool
	runtimeAddress                                                 byte
	noSerial                                                       bool
	imageInfoOffset                                                uint32
	bootPID                                                        uint16
	wanted                                                         string
	controllerHasNoSerial                                          bool
	pid                                                            uint16
	version, controllerVersion                                     string
	images                                                         []sitelPlannedImage
	areas                                                          map[byte]sitelArea
	memory                                                         map[uint32]byte
	bootMode                                                       bool
	unsubscribes                                                   int
	generation, erases, writes, activations                        int
	failWrite                                                      int
	badVerify, badController, wrongPort, badGeometry, wrongImageID bool
	zeroSequence, bufferNotice                                     bool
	badControllerType                                              bool
	controllerReenumerates                                         bool
	checkpoint                                                     func() bool
}

func makeEngageWorld(controller bool) *sitelTestDevice {
	w := &sitelTestDevice{runtimeAddress: 1, pid: 0x4056, bootPID: 0x4050, wanted: "4.1.3", imageInfoOffset: 0x100, version: "4.0.0", controllerVersion: "4.0.0", memory: map[uint32]byte{}, areas: map[byte]sitelArea{0: {Address: 0x60000, Size: 4096}, 4: {Address: 0xe2000, Size: 4096}, 3: {Address: 0x102000, Size: 4096}}}
	if controller {
		w.pid = 0x4052
	}
	for i, target := range []byte{3, 29, 27} {
		kind := []byte{0, 4, 3}[i]
		base := w.areas[kind].Address
		data := make([]byte, 4096)
		for j := range data {
			data[j] = byte(j*17 + i)
		}
		if target == 27 {
			copy(data[11:21], append([]byte("4.1.3"), make([]byte, 5)...))
			binary.LittleEndian.PutUint32(data[30:], 0x0b0e4050)
		} else {
			header := 0x100
			pointerBase := base
			identity := uint32(0x0b0e4050)
			if target == 29 {
				header = 0x400
				pointerBase = 0x08005000
				identity = 0x0b0e4032
			}
			for j, offset := range []uint32{0x80, 0x90, 0xa0, 0xc0} {
				binary.LittleEndian.PutUint32(data[header+j*4:], pointerBase+offset)
			}
			binary.LittleEndian.PutUint32(data[0x80:], identity)
			copy(data[0xc0:], []byte("4.1.3\x00"))
		}
		w.images = append(w.images, sitelPlannedImage{File: GnVFile{Name: fmt.Sprint(target), Version: "4.1.3", SitelHidTargetID: fmt.Sprintf("%02d", target), GNPAddress: "1", UpdateOrder: i}, Segments: []hexImageSegment{{Address: base, Data: data}}})
		for j := range data {
			w.memory[base+uint32(j)] = 255
		}
	}
	return w
}
func (w *sitelTestDevice) device() USBDevice {
	pid := w.pid
	if w.bootMode {
		pid = w.bootPID
	}
	path := "/isolated/usb/1-2"
	if w.wrongPort && w.generation > 0 {
		path = "/isolated/usb/1-3"
	}
	serial := "fixture-usb"
	if w.noSerial {
		serial = ""
	}
	return USBDevice{VendorID: JabraVendorID, ProductID: pid, SysPath: path, Serial: serial, attachment: &usbAttachment{fingerprint: fmt.Sprint(w.generation)}}
}
func (w *sitelTestDevice) runtime(ctx context.Context, device USBDevice) (*sitelRuntime, sitelIdentity, func() error, error) {
	r := &sitelRuntime{io: &sitelRuntimePeer{world: w}}
	id, err := r.identify(ctx, device)
	return r, id, func() error { return nil }, err
}
func (w *sitelTestDevice) wait(ctx context.Context, _ USBDevice, pid uint16) (USBDevice, error) {
	if err := ctx.Err(); err != nil {
		return USBDevice{}, err
	}
	w.generation++
	device := w.device()
	if device.ProductID != pid {
		return device, errors.New("wrong fixture mode")
	}
	return device, nil
}
func (w *sitelTestDevice) boot(ctx context.Context, _ USBDevice) (*sitelRequester, func() error, error) {
	if len(w.bootDescriptor) > 0 {
		reports, err := parseHIDReports(w.bootDescriptor)
		if err != nil {
			return nil, nil, err
		}
		in, out, err := selectSitelLayouts(reports)
		if err != nil {
			return nil, nil, err
		}
		if in != out {
			return nil, nil, errors.New("this wire fixture needs symmetric reports")
		}
		w.bootLayout = &in
	}
	peer := &sitelBootPeer{world: w}
	layout := peer.layout()
	link := &sitelLink{io: peer, in: layout, out: layout, timeout: 10 * time.Millisecond}
	if err := link.start(ctx); err != nil {
		return nil, nil, err
	}
	return &sitelRequester{link: link, address: 1, timeout: time.Second}, func() error { return nil }, nil
}

type sitelRuntimePeer struct {
	world  *sitelTestDevice
	queue  [][]byte
	closed bool
}

func (p *sitelRuntimePeer) event(class byte, body ...byte) {
	p.queue = append(p.queue, append([]byte{5, 0, 1, 0, byte(5 + len(body)), class}, body...))
}
func (p *sitelRuntimePeer) Write(ctx context.Context, raw []byte) error {
	if p.closed {
		return syscall.ENODEV
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	w := p.world
	if len(raw) != 64 || raw[0] != 5 || (raw[1] != w.runtimeAddress && raw[1] != 3) {
		return errors.New("bad runtime route")
	}
	kind := raw[4] & 0xc0
	length := int(raw[4] & 63)
	class := raw[5]
	body := raw[6 : length+1]
	if kind == 0x40 {
		if class != 2 || len(body) != 1 {
			return errors.New("unexpected runtime query")
		}
		var data []byte
		switch body[0] {
		case 0x11:
			data = make([]byte, 2)
			binary.LittleEndian.PutUint16(data, w.pid)
		case 1:
			text := "fixture-headset"
			if raw[1] == w.runtimeAddress && w.noSerial {
				data = []byte{0}
				break
			}
			if raw[1] == 3 && w.controllerHasNoSerial {
				p.queue = append(p.queue, []byte{5, 0, 3, raw[3], 0xc6, 0xfe, 1})
				return nil
			}
			if raw[1] == 3 {
				text = "fixture-controller"
			}
			data = append([]byte{byte(len(text))}, text...)
		case 2:
			data = []byte{2, 1, 0x72}
			if raw[1] == 3 {
				data = []byte{2, 3, 5}
			}
		case 3:
			text := w.version
			if raw[1] == 3 {
				text = w.controllerVersion
			}
			data = append([]byte{byte(len(text))}, text...)
		case 0x13:
			data = []byte{byte(w.bootPID), byte(w.bootPID >> 8)}
		case 0x14:
			data = []byte{4}
		default:
			return errors.New("unexpected IDENT opcode")
		}
		p.queue = append(p.queue, append([]byte{5, 0, raw[1], raw[3], 0xc0 | byte(6+len(data)), 2, body[0]}, data...))
		return nil
	}
	if kind == 0 && class == 13 && bytes.Equal(body, []byte{1, 5, 0}) {
		if w.badControllerType {
			p.event(13, 1, 5, 3)
		} else {
			p.event(13, 1, 2, 3)
		}
		return nil
	}
	if kind == 0 && class == 13 && bytes.Equal(body, []byte{2, 5, 0}) {
		w.unsubscribes++
		return nil
	}
	if kind != 0x80 || class != 7 {
		return errors.New("unknown runtime mutation")
	}
	if w.checkpoint != nil && !w.checkpoint() {
		return errors.New("mutation without durable checkpoint")
	}
	if len(body) == 0 {
		w.bootMode = true
	} else if bytes.Equal(body, []byte{2}) {
		w.activations++
		p.event(7, 1, 1)
		p.event(13, 2, 2, 3)
		p.event(7, 1, 4)
		if !w.badController {
			w.controllerVersion = "4.1.3"
		}
		p.event(7, 1, 5)
		if w.controllerReenumerates {
			p.closed = true
		}
	} else {
		return errors.New("unexpected DFU command")
	}
	p.queue = append(p.queue, append([]byte{5, 0, raw[1], raw[3], 0xca, 0xff}, raw[1:6]...))
	return nil
}
func (p *sitelRuntimePeer) Read(ctx context.Context) ([]byte, error) {
	if len(p.queue) == 0 {
		if p.closed {
			return nil, syscall.ENODEV
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	v := p.queue[0]
	p.queue = p.queue[1:]
	return v, nil
}

type sitelBootPeer struct {
	world             *sitelTestDevice
	endpoints         map[byte]*sitelTestDevice
	onBoot            func(byte) error
	onPacket          func([]byte) ([]byte, error)
	queue             [][]byte
	fragment, message byte
	incoming          []byte
	total             int
	currentMessage    byte
	nextHost          byte
	lastMessage       byte
	haveLast          bool
	dropAck           int
}

func (p *sitelBootPeer) layout() sitelHIDLayout {
	if p.world != nil && p.world.bootLayout != nil {
		return *p.world.bootLayout
	}
	return sitelHIDLayout{ReportID: 10, ReportBytes: 64, MaxMessage: 1024}
}
func (p *sitelBootPeer) control(kind, value byte) {
	raw := make([]byte, p.layout().ReportBytes)
	raw[0] = p.layout().ReportID
	raw[1] = kind<<4 | p.fragment
	raw[2] = value
	p.fragment = (p.fragment + 1) & 15
	p.queue = append(p.queue, raw)
}
func (p *sitelBootPeer) reply(data []byte) {
	for offset := 0; offset < len(data); {
		raw := make([]byte, p.layout().ReportBytes)
		raw[0] = p.layout().ReportID
		head := 2
		if offset == 0 {
			raw[1] = 0x30 | p.fragment
			binary.LittleEndian.PutUint16(raw[2:4], uint16(len(data)))
			raw[4] = p.message
			head = 5
		} else {
			raw[1] = 0x40 | p.fragment
		}
		p.fragment = (p.fragment + 1) & 15
		count := copy(raw[head:], data[offset:])
		offset += count
		p.queue = append(p.queue, raw)
	}
	p.message++
}
func (p *sitelBootPeer) Write(ctx context.Context, raw []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(raw) != p.layout().ReportBytes || raw[0] != p.layout().ReportID {
		return errors.New("bad HP report")
	}
	if raw[1]>>4 == 1 {
		p.nextHost = (raw[1] + 1) & 15
		p.control(2, 0)
		return nil
	}
	if raw[1]&15 != p.nextHost {
		return errors.New("host fragment sequence mismatch")
	}
	p.nextHost = (p.nextHost + 1) & 15
	switch raw[1] >> 4 {
	case 5:
		return nil
	case 3:
		p.total = int(binary.LittleEndian.Uint16(raw[2:4]))
		p.currentMessage = raw[4]
		p.incoming = append([]byte(nil), raw[5:min(len(raw), 5+p.total)]...)
	case 4:
		if len(p.incoming) >= p.total {
			return errors.New("orphan continuation")
		}
		n := min(len(raw)-2, p.total-len(p.incoming))
		p.incoming = append(p.incoming, raw[2:2+n]...)
	default:
		return errors.New("unknown HP message")
	}
	if len(p.incoming) == p.total {
		if !p.haveLast || p.currentMessage != p.lastMessage {
			response, err := p.handle(p.incoming)
			if err != nil {
				return err
			}
			if p.world.bufferNotice && p.incoming[5] == 3 && response[4] == 15 {
				notice := append([]byte(nil), response...)
				notice[6] = 1
				p.reply(notice)
			}
			p.reply(response)
			p.haveLast = true
			p.lastMessage = p.currentMessage
		}
		if p.dropAck > 0 {
			p.dropAck--
		} else {
			p.control(5, p.currentMessage)
		}
	}
	return nil
}
func (p *sitelBootPeer) Read(ctx context.Context) ([]byte, error) {
	if len(p.queue) == 0 {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	v := p.queue[0]
	p.queue = p.queue[1:]
	return v, nil
}
func independentSitelCRC(data []byte) uint16 {
	crc := uint16(65535)
	for _, b := range data {
		crc ^= uint16(b) << 8
		for i := 0; i < 8; i++ {
			if crc&0x8000 != 0 {
				crc = (crc << 1) ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}
func (p *sitelBootPeer) handle(packet []byte) ([]byte, error) {
	if p.onPacket != nil {
		return p.onPacket(packet)
	}
	w := p.world
	wireAddress, areaMode := byte(1), byte(3)
	if p.endpoints != nil && len(packet) > 0 {
		w = p.endpoints[packet[0]]
		if w == nil {
			return nil, errors.New("unknown DECT component address")
		}
		wireAddress = packet[0]
	}
	if w.ota {
		wireAddress, areaMode = 4, 1
	}
	if len(packet) < 6 || packet[0] != wireAddress || packet[1] != 0 || packet[4] != 15 || packet[3]&0xc0 != 0x40 {
		return nil, errors.New("bad FWU message")
	}
	op := packet[5]
	args := packet[6:]
	var body []byte
	switch op {
	case 0:
		body = make([]byte, 19)
		id := uint32(0x0b0e0000) | uint32(w.bootPID)
		if w.wrongImageID {
			id++
		}
		binary.LittleEndian.PutUint32(body, id)
		binary.LittleEndian.PutUint32(body[4:], w.imageInfoOffset)
		sector := w.testSectorSize()
		if w.badGeometry {
			sector = 0
		}
		binary.LittleEndian.PutUint32(body[8:], sector)
		binary.LittleEndian.PutUint32(body[12:], w.testWriteSize())
		body[17] = 1
		if w.infoVersionZero {
			body[17] = 0
			binary.LittleEndian.PutUint32(body[8:], 4096)
		}
		if w.applicationMode {
			body[16] = 1
		}
		if w.ota {
			body[16] = 1
		}
	case 1:
		wantMode := areaMode
		if w.ota {
			if args[1] == 0 {
				wantMode = 3
			} else {
				wantMode = 1
			}
		}
		if len(args) != 2 || args[0] != wantMode {
			return nil, errors.New("bad area query")
		}
		area := w.areas[args[1]]
		body = make([]byte, 17+5)
		binary.LittleEndian.PutUint32(body, area.Address)
		binary.LittleEndian.PutUint32(body[4:], area.Size)
		body[16] = 5
		copy(body[17:], "4.0.0")
	case 2, 3, 4:
		if op != 4 && w.checkpoint != nil && !w.checkpoint() {
			return nil, errors.New("flash write before durable checkpoint")
		}
		if len(args) < 4 {
			return nil, errors.New("missing address")
		}
		address := binary.LittleEndian.Uint32(args)
		if _, ok := w.memory[address]; !ok {
			return nil, errors.New("write outside fixture flash")
		}
		if op == 2 {
			if address%w.testSectorSize() != 0 || len(args) != 4 {
				return nil, errors.New("bad erase")
			}
			w.erases++
			for i := uint32(0); i < w.testSectorSize(); i++ {
				w.memory[address+i] = 255
			}
			body = []byte{0}
		}
		if op == 3 {
			if packet[3] != 0x4b || len(args) <= 4 || len(args) > 4+int(w.testWriteSize()) {
				return nil, errors.New("bad variable write request")
			}
			w.writes++
			if w.failWrite > 0 && w.writes == w.failWrite {
				return []byte{0, wireAddress, packet[2], 0xc6, 0xfe, 1}, nil
			}
			for i, b := range args[4:] {
				w.memory[address+uint32(i)] = b
			}
			body = []byte{0}
		}
		if op == 4 {
			if len(args) != 8 {
				return nil, errors.New("bad CRC request")
			}
			count := binary.LittleEndian.Uint32(args[4:])
			if count > w.testSectorSize() {
				return nil, errors.New("CRC exceeded sector")
			}
			data := make([]byte, count)
			for i := range data {
				data[i] = w.memory[address+uint32(i)]
			}
			crc := independentSitelCRC(data)
			if w.badVerify && w.writes > 0 {
				crc ^= 1
			}
			body = make([]byte, 2)
			binary.LittleEndian.PutUint16(body, crc)
		}
	case 5:
		if w.ota {
			return nil, errors.New("wireless update sent a USB boot command")
		}
		if !bytes.Equal(args, []byte{3}) {
			return nil, errors.New("wrong boot mode")
		}
		if w.applicationMode {
			w.applicationMode = false
			break
		}
		for _, image := range w.images {
			for _, segment := range image.Segments {
				for i, b := range segment.Data {
					if w.memory[segment.Address+uint32(i)] != b {
						return nil, fmt.Errorf("boot before every image verified: component %d, image %s, address %x got %02x want %02x", wireAddress, image.File.Name, segment.Address+uint32(i), w.memory[segment.Address+uint32(i)], b)
					}
				}
			}
		}
		w.bootMode = false
		w.version = w.wanted
		if p.onBoot != nil {
			if err := p.onBoot(wireAddress); err != nil {
				return nil, err
			}
		}
	default:
		return nil, errors.New("unknown FWU opcode")
	}
	sequence := packet[2]
	if w.zeroSequence {
		sequence = 0
	}
	return append([]byte{0, wireAddress, sequence, 0xc0 | byte(6+len(body)), 15, op}, body...), nil
}

func (w *sitelTestDevice) testSectorSize() uint32 {
	if w.sectorSize != 0 {
		return w.sectorSize
	}
	return 256
}
func (w *sitelTestDevice) testWriteSize() uint32 {
	if w.writeSize != 0 {
		return w.writeSize
	}
	return 128
}
