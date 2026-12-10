//go:build windows || (linux && cgo)

package engine

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf16"
)

// Background removal with the IS-Net model ("isnet-general-use", from the DIS
// project: https://github.com/xuebinqin/DIS) running on ONNX Runtime
// (https://onnxruntime.ai), entirely offline.
//
// How it works:
//
//  1. the image is scaled to 1024x1024 and turned into a float tensor
//     (channels first, values x/255 - 0.5), the format the model was trained on;
//  2. the network returns a 1024x1024 "salience" map: high where the main
//     subject is, low on the background;
//  3. the map is stretched to 0..1, scaled back to the original size and used
//     as the alpha channel of a PNG ("photo (no background).png").
//
// ONNX Runtime is a C library that exposes a single function, OrtGetApiBase.
// It returns a table of function pointers (OrtApi); every other call goes
// through that table, by index. The indexes below come from onnxruntime_c_api.h
// and never change between versions (new functions are only appended).
//
// Like pdfium, the library is loaded at run time from the program folder, so
// Mandarino works normally (without this action) when it is missing.

// ModelFile is the file name of the model, looked up in ToolDir and ToolDir/models.
const ModelFile = "isnet-general-use.onnx"

const (
	ortAPIVersion = 16   // oldest API level that has everything we use (ONNX Runtime 1.16)
	modelSide     = 1024 // the model works on 1024x1024 images
	idleUnload    = 90 * time.Second
)

// Indexes into the OrtApi function table.
const (
	ortGetErrorMessage                  = 2
	ortCreateEnv                        = 3
	ortCreateSession                    = 7
	ortRun                              = 9
	ortCreateSessionOptions             = 10
	ortSetSessionGraphOptimizationLevel = 23
	ortCreateTensorWithDataAsOrtValue   = 49
	ortGetTensorMutableData             = 51
	ortCreateCpuMemoryInfo              = 69
	ortReleaseEnv                       = 92
	ortReleaseStatus                    = 93
	ortReleaseMemoryInfo                = 94
	ortReleaseSession                   = 95
	ortReleaseValue                     = 96
	ortReleaseSessionOptions            = 100
)

var errNoBG = errors.New("background removal needs " + ortName + " and " + ModelFile + " in the same folder as Mandarino")

// bgModel is the loaded runtime and model. Loading takes a second or two and
// about 200 MB of memory, so the session is kept while the user is working and
// released after a short idle time.
var bgModel ortModel

type ortModel struct {
	mu      sync.Mutex
	lib     native
	api     uintptr // const OrtApi*
	env     uintptr // OrtEnv*
	session uintptr // OrtSession*
	mem     uintptr // OrtMemoryInfo* (CPU)
	timer   *time.Timer
}

// BackgroundRemovalAvailable reports whether the runtime and the model are present.
func BackgroundRemovalAvailable() bool {
	return findFile(ortCandidates()) != "" && findFile(modelCandidates()) != ""
}

func ortCandidates() []string {
	c := []string{filepath.Join(ToolDir, ortName)}
	if !isWindows {
		c = append(c, filepath.Join(ToolDir, "lib", ortName))
	}
	return c
}

func modelCandidates() []string {
	return []string{filepath.Join(ToolDir, ModelFile), filepath.Join(ToolDir, "models", ModelFile)}
}

func findFile(paths []string) string {
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// removeBackground writes "<name> (no background).png" next to in.
func removeBackground(ctx context.Context, in string, frac func(float64)) (string, error) {
	img, err := loadImage(ctx, in)
	if err != nil {
		return "", err
	}
	frac(0.05)
	mask, err := predictMask(ctx, img, frac)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	out := UniquePath(withSuffix(in, " (no background)", "png"))
	err = saveImage(ctx, applyMask(img, mask), "png", out, 0)
	frac(1)
	return out, err
}

// predictMask runs the model and returns the alpha mask at the image's size.
func predictMask(ctx context.Context, img image.Image, frac func(float64)) (*image.Gray, error) {
	input := modelInput(img)
	m := &bgModel
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.timer != nil {
		m.timer.Stop()
	}
	if err := m.load(); err != nil {
		return nil, err
	}
	defer m.scheduleUnload()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	frac(0.2)
	raw, err := m.run(input)
	if err != nil {
		return nil, err
	}
	frac(0.85)
	b := img.Bounds()
	return maskFromOutput(raw, b.Dx(), b.Dy()), nil
}

// ---------- pre and post processing (pure Go) ----------

// modelInput scales img to 1024x1024 and returns the tensor bytes
// (float32 little endian, layout [1][3][1024][1024], values x/255 - 0.5).
// Transparent pixels are seen as white, like in an image viewer.
func modelInput(img image.Image) []byte {
	small := resize(flatten(img), modelSide, modelSide)
	const plane = modelSide * modelSide
	buf := make([]byte, 3*plane*4)
	for y := 0; y < modelSide; y++ {
		row := small.Pix[y*small.Stride:]
		for x := 0; x < modelSide; x++ {
			i := y*modelSide + x
			for c := 0; c < 3; c++ {
				v := float32(row[x*4+c])/255 - 0.5
				binary.LittleEndian.PutUint32(buf[(c*plane+i)*4:], math.Float32bits(v))
			}
		}
	}
	return buf
}

// maskFromOutput stretches the model output to 0..255 and scales it to w x h.
func maskFromOutput(raw []byte, w, h int) *image.Gray {
	n := modelSide * modelSide
	vals := make([]float32, n)
	lo, hi := float32(math.Inf(1)), float32(math.Inf(-1))
	for i := range vals {
		v := math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
		if v != v { // NaN
			v = 0
		}
		vals[i] = v
		lo, hi = min(lo, v), max(hi, v)
	}
	span := hi - lo
	if span < 1e-6 {
		span = 1
	}
	// Build a 1024x1024 mask (as an NRGBA so resize can scale it) and resize.
	m := image.NewNRGBA(image.Rect(0, 0, modelSide, modelSide))
	for i, v := range vals {
		g := clamp8(float64((v - lo) / span * 255))
		p := m.Pix[i*4 : i*4+4]
		p[0], p[1], p[2], p[3] = g, g, g, 255
	}
	scaled := resize(m, w, h)
	out := image.NewGray(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			out.Pix[y*out.Stride+x] = scaled.Pix[y*scaled.Stride+x*4]
		}
	}
	return out
}

// applyMask returns a copy of img whose alpha is multiplied by mask.
func applyMask(img image.Image, mask *image.Gray) *image.NRGBA {
	src := toNRGBA(img)
	b := src.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			c := src.NRGBAAt(b.Min.X+x, b.Min.Y+y)
			a := uint32(c.A) * uint32(mask.Pix[y*mask.Stride+x]) / 255
			if a == 0 {
				c = color.NRGBA{} // fully transparent: clean zero pixel, compresses better
			} else {
				c.A = uint8(a)
			}
			out.SetNRGBA(x, y, c)
		}
	}
	return out
}

// ---------- ONNX Runtime ----------

// fn calls entry idx of the OrtApi table.
func (m *ortModel) fn(idx int, args ...uintptr) uintptr {
	return m.lib.callPtr(m.readPtr(m.api+uintptr(idx)*8), args...)
}

// readPtr reads a pointer stored in native memory.
func (m *ortModel) readPtr(addr uintptr) uintptr {
	return uintptr(binary.LittleEndian.Uint64(m.lib.copyOut(addr, 8)))
}

// check turns an OrtStatus* into a Go error (nil status means success).
func (m *ortModel) check(status uintptr, what string) error {
	if status == 0 {
		return nil
	}
	msg := m.cString(m.fn(ortGetErrorMessage, status))
	m.fn(ortReleaseStatus, status)
	return fmt.Errorf("%s: %s", what, msg)
}

// cString reads a NUL-terminated string from native memory (at most 2 KB).
func (m *ortModel) cString(p uintptr) string {
	if p == 0 {
		return "unknown error"
	}
	var b []byte
	for len(b) < 2048 {
		chunk := m.lib.copyOut(p+uintptr(len(b)), 1)
		if chunk[0] == 0 {
			break
		}
		b = append(b, chunk[0])
	}
	return string(b)
}

// arena hands out native memory and frees it all at once.
type arena struct {
	lib  native
	ptrs []uintptr
}

func (a *arena) bytes(b []byte) uintptr {
	p := a.lib.alloc(len(b))
	if p == 0 {
		panic("out of memory")
	}
	a.lib.copyIn(p, b)
	a.ptrs = append(a.ptrs, p)
	return p
}

func (a *arena) cstr(s string) uintptr { return a.bytes(append([]byte(s), 0)) }

// words stores 64-bit values (pointers, int64 shapes) contiguously.
func (a *arena) words(v ...uint64) uintptr {
	b := make([]byte, 8*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint64(b[i*8:], x)
	}
	return a.bytes(b)
}

func (a *arena) free() {
	for _, p := range a.ptrs {
		a.lib.free(p)
	}
	a.ptrs = nil
}

// load opens the runtime and the model once (caller holds m.mu).
func (m *ortModel) load() error {
	if m.session != 0 {
		return nil
	}
	libPath, modelPath := findFile(ortCandidates()), findFile(modelCandidates())
	if libPath == "" || modelPath == "" {
		return errNoBG
	}
	if m.lib == nil {
		lib := nativeLib()
		if err := lib.open(libPath, []string{"OrtGetApiBase"}); err != nil {
			return fmt.Errorf("could not load %s: %w", ortName, err)
		}
		// const OrtApiBase* OrtGetApiBase(void); OrtApiBase = { GetApi, GetVersionString }
		base := lib.callPtr(lib.sym("OrtGetApiBase"))
		if base == 0 {
			return fmt.Errorf("%s is not a valid ONNX Runtime", ortName)
		}
		getAPI := uintptr(binary.LittleEndian.Uint64(lib.copyOut(base, 8)))
		api := lib.callPtr(getAPI, ortAPIVersion)
		if api == 0 {
			return fmt.Errorf("%s is too old (ONNX Runtime 1.16 or newer is needed)", ortName)
		}
		m.lib, m.api = lib, api
	}

	a := &arena{lib: m.lib}
	defer a.free()
	slot := a.words(0) // receives the out-pointers below

	// OrtStatus* CreateEnv(OrtLoggingLevel level /* 3 = error */, const char* logid, OrtEnv** out)
	if m.env == 0 {
		if err := m.check(m.fn(ortCreateEnv, 3, a.cstr("mandarino"), slot), "ONNX Runtime"); err != nil {
			return err
		}
		m.env = m.readPtr(slot)
	}
	// OrtStatus* CreateCpuMemoryInfo(OrtAllocatorType /* 0 = device */, OrtMemType /* 0 = default */, OrtMemoryInfo** out)
	if m.mem == 0 {
		if err := m.check(m.fn(ortCreateCpuMemoryInfo, 0, 0, slot), "ONNX Runtime"); err != nil {
			return err
		}
		m.mem = m.readPtr(slot)
	}

	if err := m.check(m.fn(ortCreateSessionOptions, slot), "ONNX Runtime"); err != nil {
		return err
	}
	opts := m.readPtr(slot)
	defer m.fn(ortReleaseSessionOptions, opts)
	m.fn(ortSetSessionGraphOptimizationLevel, opts, 99) // ORT_ENABLE_ALL; a failure here is harmless

	// The model path is a wide string on Windows (ORTCHAR_T = wchar_t) and UTF-8 elsewhere.
	var pathPtr uintptr
	if isWindows {
		u := utf16.Encode([]rune(modelPath + "\x00"))
		b := make([]byte, 2*len(u))
		for i, c := range u {
			binary.LittleEndian.PutUint16(b[i*2:], c)
		}
		pathPtr = a.bytes(b)
	} else {
		pathPtr = a.cstr(modelPath)
	}
	// OrtStatus* CreateSession(const OrtEnv*, const ORTCHAR_T* model_path, const OrtSessionOptions*, OrtSession** out)
	if err := m.check(m.fn(ortCreateSession, m.env, pathPtr, opts, slot), "could not load the model"); err != nil {
		return err
	}
	m.session = m.readPtr(slot)
	return nil
}

// run feeds one tensor to the model and returns the bytes of "output_image"
// (float32, 1x1x1024x1024). Caller holds m.mu.
func (m *ortModel) run(input []byte) ([]byte, error) {
	a := &arena{lib: m.lib}
	defer a.free()
	data := a.bytes(input) // ORT uses this memory in place, it must stay valid until Run returns
	shape := a.words(1, 3, modelSide, modelSide)
	slot := a.words(0)

	// OrtStatus* CreateTensorWithDataAsOrtValue(const OrtMemoryInfo*, void* data, size_t len,
	//     const int64_t* shape, size_t shape_len, ONNXTensorElementDataType /* 1 = float */, OrtValue** out)
	if err := m.check(m.fn(ortCreateTensorWithDataAsOrtValue, m.mem, data, uintptr(len(input)), shape, 4, 1, slot), "ONNX Runtime"); err != nil {
		return nil, err
	}
	in := m.readPtr(slot)
	defer m.fn(ortReleaseValue, in)

	inNames := a.words(uint64(a.cstr("input_image")))
	outNames := a.words(uint64(a.cstr("output_image")))
	inputs := a.words(uint64(in))
	outputs := a.words(0)
	// OrtStatus* Run(OrtSession*, const OrtRunOptions*, const char* const* input_names,
	//     const OrtValue* const* inputs, size_t input_len, const char* const* output_names,
	//     size_t output_names_len, OrtValue** outputs)
	if err := m.check(m.fn(ortRun, m.session, 0, inNames, inputs, 1, outNames, 1, outputs), "background removal failed"); err != nil {
		return nil, err
	}
	out := m.readPtr(outputs)
	defer m.fn(ortReleaseValue, out)
	// OrtStatus* GetTensorMutableData(OrtValue*, void** out)
	if err := m.check(m.fn(ortGetTensorMutableData, out, slot), "ONNX Runtime"); err != nil {
		return nil, err
	}
	return m.lib.copyOut(m.readPtr(slot), modelSide*modelSide*4), nil
}

// scheduleUnload frees the model after a while without work (caller holds m.mu).
// The runtime library itself stays loaded: unloading DLLs is not worth the risk.
func (m *ortModel) scheduleUnload() {
	m.timer = time.AfterFunc(idleUnload, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.session != 0 {
			m.fn(ortReleaseSession, m.session)
			m.session = 0
		}
	})
}
