package zpl

import "testing"

// FuzzDesenhar garante que nenhuma etiqueta malformada derruba o emulador.
// Para procurar mais: go test ./internal/zpl -run XXX -fuzz FuzzDesenhar
func FuzzDesenhar(f *testing.F) {
	f.Add([]byte("^XA^FO10,10^A0N,30,30^FDOla^FS^BY2^BCN,50^FD123^FS^BQN,2,4^FDQA,x^FS^XZ"))
	f.Add([]byte("^XA^FB100,2^FDabc^FS^GB10,10,2^FS^PQ3^XZ"))
	f.Fuzz(func(t *testing.T, b []byte) {
		Desenhar(b, Midia{Dpmm: 8, LarguraMM: 60, AlturaMM: 40})
		Ler(b)
	})
}
