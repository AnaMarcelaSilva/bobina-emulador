package escpos

import "testing"

// FuzzDesenhar garante que nenhum fluxo de bytes derruba o emulador: o que
// chega pela rede vem de sistemas em teste, muitas vezes com defeito. As
// entradas que já derrubaram o desenho (Code 128 sem conjunto, "{" no fim,
// GS ( k sem dados) ficam em testdata/fuzz e rodam em todo "go test".
// Para procurar mais: go test ./internal/escpos -run XXX -fuzz FuzzDesenhar
func FuzzDesenhar(f *testing.F) {
	f.Add([]byte("\x1b@OLA\n\x1dV\x00"))
	f.Add([]byte("\x1dk\x49\x05{C123\x1d(k\x03\x001P0"))
	f.Add([]byte("\x1dv0\x00\x02\x00\x02\x00\xff\xff\xff\xff"))
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, m := range []Modo{ModoESCPOS, ModoBematech} {
			Desenhar(LerNoModo(b, m), Papel{Colunas: 48, Pontos: 576, PaginaCodigo: 2})
		}
	})
}
