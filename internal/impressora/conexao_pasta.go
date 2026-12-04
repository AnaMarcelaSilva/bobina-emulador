package impressora

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// vigiaPasta imprime os arquivos (.prn, .txt, .bin...) que aparecem numa
// pasta, como uma fila de impressão. Cada arquivo impresso vai para a
// subpasta "impressos". Desligada, os arquivos ficam esperando na pasta.
//
// Só arquivos com extensão de impressão são tocados: se a pasta for
// configurada errado (a pasta de documentos, por exemplo), nada mais é movido.
type vigiaPasta struct {
	parada   chan struct{}
	terminou chan struct{}
}

const subpastaImpressos = "impressos"

// extensoesImpressao são os arquivos que um sistema manda para uma
// impressora "em arquivo".
var extensoesImpressao = map[string]bool{
	".prn": true, ".txt": true, ".bin": true, ".raw": true, ".zpl": true, ".esc": true, ".dat": true,
}

func iniciarPasta(imp *Impressora, cfg Config) (conexao, string, error) {
	if strings.TrimSpace(cfg.Pasta) == "" {
		return nil, "", errors.New("nenhuma pasta configurada: abra Configurar e informe a pasta que o sistema usa")
	}
	pasta := caminhoPasta(cfg.Pasta)
	if err := prepararPasta(pasta); err != nil {
		return nil, "", err
	}
	v := &vigiaPasta{parada: make(chan struct{}), terminou: make(chan struct{})}
	go v.vigiar(imp, pasta)
	return v, pasta, nil
}

// prepararPasta cria a pasta (e a subpasta dos impressos) se faltar, e
// explica o problema em palavras quando não dá.
func prepararPasta(pasta string) error {
	if info, err := os.Stat(pasta); err == nil && !info.IsDir() {
		return fmt.Errorf("%s é um arquivo, não uma pasta", pasta)
	}
	err := os.MkdirAll(filepath.Join(pasta, subpastaImpressos), 0o755)
	switch {
	case err == nil:
	case errors.Is(err, os.ErrPermission):
		return fmt.Errorf("sem permissão para usar a pasta %s: escolha outra ou ajuste as permissões", pasta)
	default:
		return fmt.Errorf("não foi possível usar a pasta %s: %v", pasta, err)
	}
	// Mover para "impressos" precisa de escrita na própria pasta.
	teste, err := os.CreateTemp(pasta, ".bobina-teste-*")
	if err != nil {
		return fmt.Errorf("sem permissão para gravar na pasta %s: os arquivos não poderiam ir para impressos", pasta)
	}
	teste.Close()
	os.Remove(teste.Name())
	return nil
}

func (v *vigiaPasta) vigiar(imp *Impressora, pasta string) {
	// Um arquivo só é lido quando o tamanho para de mudar, para não pegar
	// pela metade um arquivo que ainda está sendo gravado.
	defer close(v.terminou)
	tamanhos := map[string]int64{}
	t := time.NewTicker(400 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-v.parada:
			return
		case <-t.C:
		}
		if !imp.Config().Estado.Ligada {
			continue
		}
		entradas, err := os.ReadDir(pasta)
		if err != nil {
			// A pasta sumiu ou perdeu a permissão com a impressora ligada:
			// recria se der e, se não der, mostra no painel em vez de
			// ficar calada.
			if errPrep := prepararPasta(pasta); errPrep != nil {
				imp.definirErro("A pasta parou de funcionar: " + errPrep.Error() + ".")
			}
			continue
		}
		imp.definirErro("")
		vistos := map[string]bool{}
		for _, e := range entradas {
			nome := e.Name()
			if e.IsDir() || strings.HasPrefix(nome, ".") || !extensoesImpressao[strings.ToLower(filepath.Ext(nome))] {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			vistos[nome] = true
			anterior, conhecido := tamanhos[nome]
			tamanhos[nome] = info.Size()
			if !conhecido || anterior != info.Size() {
				continue
			}
			caminho := filepath.Join(pasta, nome)
			dados, err := os.ReadFile(caminho)
			if err != nil {
				continue
			}
			destino := filepath.Join(pasta, subpastaImpressos, time.Now().Format("20060102-150405.000-")+nome)
			if err := os.Rename(caminho, destino); err != nil {
				imp.evento("erro", "Não foi possível mover "+nome+": "+err.Error(), "", 0)
				continue
			}
			delete(tamanhos, nome)
			imp.evento("conexao", "Arquivo encontrado na pasta: "+nome, destino, 0)
			s := novaSessao(imp, "arquivo "+nome, nil)
			s.Receber(dados)
			s.Encerrar()
			select {
			case <-v.parada:
				return // desligada no meio da fila: o resto espera na pasta
			default:
			}
		}
		for nome := range tamanhos {
			if !vistos[nome] {
				delete(tamanhos, nome)
			}
		}
	}
}

// Parar encerra a vigia e espera o arquivo que estiver sendo impresso.
func (v *vigiaPasta) Parar() {
	close(v.parada)
	select {
	case <-v.terminou:
	case <-time.After(2 * time.Second):
	}
}
