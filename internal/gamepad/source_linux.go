//go:build linux

// Linux input source: evdev for generic/Xbox pads, hidraw + parseSony for
// PlayStation pads (mirrors the Windows XInput + Sony HID split). No keyboard
// capture: Wayland has no global key grab, so Keyboard is a no-op and
// DesktopFocused reports true (pad input flows whenever play mode is on).
package gamepad

import (
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// evdev / hidraw ioctl numbers (asm-generic/ioctl.h): dir<<30 | size<<16 | type<<8 | nr.
func ioc(dir, typ, nr, size uintptr) uintptr { return dir<<30 | size<<16 | typ<<8 | nr }
func eviocgbit(ev, size uintptr) uintptr     { return ioc(2, 'E', 0x20+ev, size) }
func eviocgabs(abs uintptr) uintptr          { return ioc(2, 'E', 0x40+abs, 24) }
func eviocgID() uintptr                      { return ioc(2, 'E', 0x02, 8) }
func hidiocgfeature(size uintptr) uintptr    { return ioc(3, 'H', 0x07, size) }

func ioctl(fd, req uintptr, arg unsafe.Pointer) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
	if errno != 0 {
		return errno
	}
	return nil
}

func hasBit(buf []byte, bit uint) bool {
	return int(bit/8) < len(buf) && buf[bit/8]&(1<<(bit%8)) != 0
}

type absInfo struct {
	min, max int32
	ok       bool
}

func getAbs(fd, code uintptr) absInfo {
	var b [24]byte // struct input_absinfo: value,min,max,fuzz,flat,resolution
	if ioctl(fd, eviocgabs(code), unsafe.Pointer(&b[0])) != nil {
		return absInfo{}
	}
	return absInfo{
		min: int32(binary.LittleEndian.Uint32(b[4:8])),
		max: int32(binary.LittleEndian.Uint32(b[8:12])),
		ok:  true,
	}
}

func deviceID(fd uintptr) (vendor, product uint16) {
	var b [8]byte // struct input_id: bustype,vendor,product,version
	if ioctl(fd, eviocgID(), unsafe.Pointer(&b[0])) != nil {
		return 0, 0
	}
	return binary.LittleEndian.Uint16(b[2:4]), binary.LittleEndian.Uint16(b[4:6])
}

func isGamepad(fd uintptr) bool {
	var types [8]byte
	if ioctl(fd, eviocgbit(0, 8), unsafe.Pointer(&types[0])) != nil {
		return false
	}
	if !hasBit(types[:], 1) || !hasBit(types[:], 3) { // EV_KEY + EV_ABS
		return false
	}
	var keys [96]byte
	if ioctl(fd, eviocgbit(1, 96), unsafe.Pointer(&keys[0])) != nil {
		return false
	}
	if !hasBit(keys[:], 0x130) { // BTN_A / BTN_GAMEPAD
		return false
	}
	var abs [8]byte
	if ioctl(fd, eviocgbit(3, 8), unsafe.Pointer(&abs[0])) != nil {
		return false
	}
	return hasBit(abs[:], 0x00) || hasBit(abs[:], 0x10) // ABS_X or ABS_HAT0X
}

func normalizeAxis(v int32, a absInfo) int32 {
	if !a.ok || a.max <= a.min {
		return 0
	}
	center := (int64(a.min) + int64(a.max)) / 2
	half := (int64(a.max) - int64(a.min)) / 2
	if half == 0 {
		return 0
	}
	n := (int64(v) - center) * 32767 / half
	if n > 32767 {
		n = 32767
	}
	if n < -32767 {
		n = -32767
	}
	return int32(n)
}

func normalizeTrigger(v int32, a absInfo) int32 {
	if !a.ok || a.max <= a.min {
		return 0
	}
	n := (int64(v) - int64(a.min)) * 255 / (int64(a.max) - int64(a.min))
	if n < 0 {
		n = 0
	}
	if n > 255 {
		n = 255
	}
	return int32(n)
}

type evdevCfg struct {
	sony bool
	abs  [6]absInfo // ABS_X, ABS_Y, ABS_Z, ABS_RX, ABS_RY, ABS_RZ
}

// build turns raw evdev state into the same ControllerState the Windows
// source produces. Face buttons follow the RetroPad/Nintendo positions used
// by the wallpaper: east=A, south=B, west=Y, north=X.
func (c evdevCfg) build(raw [6]int32, hat [2]int32, keys [1024]bool) ControllerState {
	lx := normalizeAxis(raw[0], c.abs[0])
	ly := normalizeAxis(raw[1], c.abs[1])
	var rx, ry, lt, rt int32
	if c.sony { // Sony: right stick Z/RZ, triggers RX/RY
		rx, ry = normalizeAxis(raw[2], c.abs[2]), normalizeAxis(raw[5], c.abs[5])
		lt, rt = normalizeTrigger(raw[3], c.abs[3]), normalizeTrigger(raw[4], c.abs[4])
	} else { // spec/xpad: right stick RX/RY, triggers Z/RZ
		rx, ry = normalizeAxis(raw[3], c.abs[3]), normalizeAxis(raw[4], c.abs[4])
		lt, rt = normalizeTrigger(raw[2], c.abs[2]), normalizeTrigger(raw[5], c.abs[5])
	}
	ax := [4]int16{padAxis(lx), padAxis(ly), padAxis(rx), padAxis(ry)}

	var m uint32
	set := func(cond bool, bit uint) {
		if cond {
			m |= 1 << bit
		}
	}
	set(hat[0] < 0 || keys[0x222], ButtonLeft)
	set(hat[0] > 0 || keys[0x223], ButtonRight)
	set(hat[1] < 0 || keys[0x220], ButtonUp)
	set(hat[1] > 0 || keys[0x221], ButtonDown)
	set(keys[0x130], ButtonB) // south
	set(keys[0x131], ButtonA) // east
	if c.sony {               // BTN_NORTH=Triangle, BTN_WEST=Square
		set(keys[0x133], ButtonX)
		set(keys[0x134], ButtonY)
	} else { // xpad: BTN_X=west, BTN_Y=north
		set(keys[0x133], ButtonY)
		set(keys[0x134], ButtonX)
	}
	set(keys[0x136], ButtonL)
	set(keys[0x137], ButtonR)
	set(keys[0x13a], ButtonSelect)
	set(keys[0x13b], ButtonStart)
	set(lt > triggerOn || keys[0x138], ButtonL2)
	set(rt > triggerOn || keys[0x139], ButtonR2)
	set(keys[0x13d], ButtonL3)
	set(keys[0x13e], ButtonR3)
	digital := m

	// Legacy mask: drop the digital-only bits, add stick->D-pad and trigger->shoulder aliases.
	legacy := m &^ (1<<ButtonL2 | 1<<ButtonR2 | 1<<ButtonL3 | 1<<ButtonR3)
	set2 := func(cond bool, bit uint) {
		if cond {
			legacy |= 1 << bit
		}
	}
	set2(ax[1] < -hidStickPress, ButtonUp)
	set2(ax[1] > hidStickPress, ButtonDown)
	set2(ax[0] < -hidStickPress, ButtonLeft)
	set2(ax[0] > hidStickPress, ButtonRight)
	set2(lt > 128, ButtonL)
	set2(rt > 128, ButtonR)
	return ControllerState{Buttons: legacy, DigitalButtons: digital, Axes: ax, Connected: true}
}

type linuxPad struct {
	mu    sync.Mutex
	f     *os.File
	born  time.Time
	alive bool
	st    ControllerState
}

type linuxSource struct {
	mu       sync.Mutex
	pads     map[string]*linuxPad
	lastScan time.Time
}

func NewSource() Source { return &linuxSource{pads: make(map[string]*linuxPad)} }

var (
	_ Source         = (*linuxSource)(nil)
	_ detailedSource = (*linuxSource)(nil)
)

func (s *linuxSource) Controller() (uint32, bool) {
	st := s.DetailedController()
	return st.Buttons, st.Connected
}

func (s *linuxSource) DetailedController() ControllerState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pads) == 0 && time.Since(s.lastScan) >= time.Second {
		s.lastScan = time.Now()
		sonyHid := s.scanHidraw()
		s.scanEvdev(sonyHid > 0)
	}
	paths := make([]string, 0, len(s.pads))
	for p := range s.pads {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var out ControllerState
	for _, path := range paths {
		pad := s.pads[path]
		pad.mu.Lock()
		if pad.alive && !pad.st.Connected && time.Since(pad.born) > 3*time.Second {
			pad.alive = false // a node that never reports (e.g. a secondary HID interface)
			_ = pad.f.Close()
		}
		alive, st := pad.alive, pad.st
		pad.mu.Unlock()
		if !alive {
			delete(s.pads, path)
			continue
		}
		out.Buttons |= st.Buttons
		out.DigitalButtons |= st.DigitalButtons
		if !out.Connected {
			out.Axes = st.Axes
		}
		out.Connected = out.Connected || st.Connected
	}
	return out
}

func (s *linuxSource) scanEvdev(skipSony bool) {
	paths, _ := filepath.Glob("/dev/input/event*")
	sort.Strings(paths)
	for _, path := range paths {
		if _, ok := s.pads[path]; ok {
			continue
		}
		f, err := os.OpenFile(path, os.O_RDONLY, 0)
		if err != nil {
			continue
		}
		fd := f.Fd()
		if !isGamepad(fd) {
			_ = f.Close()
			continue
		}
		vendor, _ := deviceID(fd)
		sony := vendor == sonyVendor
		if sony && skipSony { // already covered by the hidraw path
			_ = f.Close()
			continue
		}
		cfg := evdevCfg{sony: sony}
		for i, code := range []uintptr{0x00, 0x01, 0x02, 0x03, 0x04, 0x05} {
			cfg.abs[i] = getAbs(fd, code)
		}
		pad := &linuxPad{f: f, born: time.Now(), alive: true}
		s.pads[path] = pad
		go s.readEvdev(f, pad, cfg)
	}
}

func (s *linuxSource) readEvdev(f *os.File, pad *linuxPad, cfg evdevCfg) {
	defer func() {
		_ = f.Close()
		pad.mu.Lock()
		pad.alive, pad.st = false, ControllerState{}
		pad.mu.Unlock()
	}()
	var raw [6]int32
	var hat [2]int32
	var keys [1024]bool
	buf := make([]byte, 24) // struct input_event on 64-bit: timeval(16) + type(2) + code(2) + value(4)
	for {
		if _, err := io.ReadFull(f, buf); err != nil {
			return
		}
		typ := binary.LittleEndian.Uint16(buf[16:18])
		code := binary.LittleEndian.Uint16(buf[18:20])
		val := int32(binary.LittleEndian.Uint32(buf[20:24]))
		switch typ {
		case 1: // EV_KEY
			if code < 1024 && val != 2 {
				keys[code] = val != 0
			}
		case 3: // EV_ABS
			switch code {
			case 0x00:
				raw[0] = val
			case 0x01:
				raw[1] = val
			case 0x02:
				raw[2] = val
			case 0x03:
				raw[3] = val
			case 0x04:
				raw[4] = val
			case 0x05:
				raw[5] = val
			case 0x10:
				hat[0] = val
			case 0x11:
				hat[1] = val
			}
		case 0: // EV_SYN
			st := cfg.build(raw, hat, keys)
			pad.mu.Lock()
			pad.st, pad.alive = st, true
			pad.mu.Unlock()
		}
	}
}

func (s *linuxSource) scanHidraw() int {
	opened := 0
	entries, _ := os.ReadDir("/sys/class/hidraw")
	for _, e := range entries {
		name := e.Name()
		path := "/dev/" + name
		if _, ok := s.pads[path]; ok {
			continue
		}
		uevent, err := os.ReadFile("/sys/class/hidraw/" + name + "/device/uevent")
		if err != nil {
			continue
		}
		vendor, product, ok := hidID(string(uevent))
		if !ok {
			continue
		}
		kind := sonyKindOf(vendor, product)
		if kind == notSony {
			continue
		}
		f, err := os.OpenFile(path, os.O_RDONLY, 0)
		if err != nil {
			continue
		}
		if kind == kindDualSense {
			wakeDualSense(f.Fd()) // switch a Bluetooth DualSense to full reports
		}
		pad := &linuxPad{f: f, born: time.Now(), alive: true}
		s.pads[path] = pad
		go s.readHidraw(f, pad, kind)
		opened++
	}
	return opened
}

func hidID(uevent string) (vendor, product uint16, ok bool) {
	for _, line := range strings.Split(uevent, "\n") {
		if !strings.HasPrefix(line, "HID_ID=") {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(line, "HID_ID="), ":")
		if len(parts) != 3 {
			return 0, 0, false
		}
		v, e1 := strconv.ParseUint(parts[1], 16, 32)
		p, e2 := strconv.ParseUint(parts[2], 16, 32)
		if e1 != nil || e2 != nil {
			return 0, 0, false
		}
		return uint16(v), uint16(p), true
	}
	return 0, 0, false
}

func wakeDualSense(fd uintptr) {
	var buf [64]byte
	buf[0] = 0x05 // calibration feature report, same trick as the Windows wakeBluetooth
	_ = ioctl(fd, hidiocgfeature(64), unsafe.Pointer(&buf[0]))
}

func (s *linuxSource) readHidraw(f *os.File, pad *linuxPad, kind sonyKind) {
	defer func() {
		_ = f.Close()
		pad.mu.Lock()
		pad.alive, pad.st = false, ControllerState{}
		pad.mu.Unlock()
	}()
	buf := make([]byte, 128)
	for {
		n, err := f.Read(buf)
		if err != nil || n == 0 {
			return
		}
		if st, ok := parseSony(kind, buf[:n]); ok {
			pad.mu.Lock()
			pad.st, pad.alive = st, true
			pad.mu.Unlock()
		}
	}
}

// Wayland gives no queryable "desktop focus" and no global key grab. Report
// focused so pad input flows whenever play mode is on; keyboard stays a no-op.
func (s *linuxSource) DesktopFocused() bool { return true }
func (s *linuxSource) Keyboard() Keyboard   { return linuxKeyboard{} }

type linuxKeyboard struct{}

func (linuxKeyboard) Start(chan<- struct{}) {}
func (linuxKeyboard) Stop()                 {}
func (linuxKeyboard) SetGrab(bool)          {}
func (linuxKeyboard) Keys() uint32          { return 0 }
func (linuxKeyboard) PausePresses() int     { return 0 }
