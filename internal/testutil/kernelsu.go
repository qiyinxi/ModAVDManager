package testutil

import "encoding/binary"

// KernelSUTestModule returns a minimal ELF fixture with loader metadata and symbols.
func KernelSUTestModule(name, vermagic string, unloadable bool) []byte {
	const (
		headerSize  = 64
		sectionSize = 64
		symbolSize  = 24
	)
	var byteOrder = binary.LittleEndian
	shstr := []byte("\x00.shstrtab\x00.modinfo\x00.strtab\x00.symtab\x00")
	modinfo := []byte("name=" + name + "\x00vermagic=" + vermagic + "\x00")
	symbol := "init_module"
	if unloadable {
		symbol = "cleanup_module"
	}
	strtab := []byte("\x00" + symbol + "\x00")
	buf := make([]byte, headerSize)
	copy(buf, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1})
	byteOrder.PutUint16(buf[16:], 1)
	byteOrder.PutUint16(buf[18:], 62)
	byteOrder.PutUint32(buf[20:], 1)
	byteOrder.PutUint16(buf[52:], headerSize)
	byteOrder.PutUint16(buf[58:], sectionSize)
	byteOrder.PutUint16(buf[60:], 5)
	byteOrder.PutUint16(buf[62:], 1)

	sections := [][]byte{shstr, modinfo, strtab, make([]byte, 2*symbolSize)}
	byteOrder.PutUint32(sections[3][symbolSize:], 1)
	sections[3][symbolSize+4] = 0x12
	byteOrder.PutUint16(sections[3][symbolSize+6:], 2)
	var offsets []int
	for _, data := range sections {
		offsets = append(offsets, len(buf))
		buf = append(buf, data...)
	}
	for len(buf)%8 != 0 {
		buf = append(buf, 0)
	}
	table := len(buf)
	byteOrder.PutUint64(buf[40:], uint64(table))
	buf = append(buf, make([]byte, 5*sectionSize)...)
	for i, nameOffset := range []uint32{1, 11, 20, 28} {
		header := buf[table+(i+1)*sectionSize:]
		byteOrder.PutUint32(header, nameOffset)
		byteOrder.PutUint32(header[4:], []uint32{3, 1, 3, 2}[i])
		byteOrder.PutUint64(header[24:], uint64(offsets[i]))
		byteOrder.PutUint64(header[32:], uint64(len(sections[i])))
		byteOrder.PutUint64(header[48:], 1)
		if i == 3 {
			byteOrder.PutUint32(header[40:], 3)
			byteOrder.PutUint32(header[44:], 1)
			byteOrder.PutUint64(header[56:], symbolSize)
		}
	}
	return buf
}
