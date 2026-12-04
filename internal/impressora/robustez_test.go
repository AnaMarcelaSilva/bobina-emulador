package impressora

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Os testes daqui cobrem o que acontece com uma ou várias impressoras quando
// a porta é disputada e quando a conexão é trocada, desligada ou apagada:
// nada pode ficar ocupado nem preso.

// semExemplos evita que um teste que cai nos exemplos abra as portas
// 9100/9101 ou a serial virtual da instância que a pessoa está usando.
func semExemplos(t *testing.T) {
	t.Helper()
	antes := criarExemplos
	criarExemplos = func() []Config { return nil }
	t.Cleanup(func() { criarExemplos = antes })
}

func gravarConfig(t *testing.T, cfgs any) string {
	t.Helper()
	arquivo := filepath.Join(t.TempDir(), "impressoras.json")
	var b []byte
	switch v := cfgs.(type) {
	case string:
		b = []byte(v)
	default:
		b, _ = json.Marshal(v)
	}
	if err := os.WriteFile(arquivo, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return arquivo
}

func abrir(t *testing.T, arquivo string) *Gerenciador {
	t.Helper()
	g, err := Novo(arquivo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Encerrar)
	return g
}

// portaEstaLivre diz se outro programa conseguiria escutar na porta agora.
func portaEstaLivre(porta int) bool {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(porta)))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

func aceitaConexao(porta int) bool {
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(porta)), 500*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func esperarQue(t *testing.T, limite time.Duration, oQue string, cond func() bool) {
	t.Helper()
	fim := time.Now().Add(limite)
	for time.Now().Before(fim) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("depois de %s, ainda não: %s", limite, oQue)
}

// A configuração real que motivou estes testes: duas impressoras de rede na
// mesma porta e uma serial que guardou a porta de quando era de rede.
func TestPortaRepetidaNoArquivo(t *testing.T) {
	semExemplos(t)
	porta := portaLivre(t)
	arquivo := gravarConfig(t, []Config{
		{ID: "cozinha", Nome: "Cozinha", Conexao: Pasta, Pasta: t.TempDir(), Host: "0.0.0.0", Porta: porta, Estado: Estado{Ligada: true}},
		{ID: "padrao", Nome: "Padrão", Conexao: Rede, Host: "127.0.0.1", Porta: porta, Estado: Estado{Ligada: true}},
		{ID: "balcao", Nome: "Balcão", Conexao: Rede, Host: "127.0.0.1", Porta: porta, Estado: Estado{Ligada: true}},
	})
	g := abrir(t, arquivo)

	if r := g.Buscar("cozinha").Resumo(); r.Erro != "" || r.Porta != 0 || r.Host != "" {
		t.Errorf("a porta de uma impressora que não é de rede deveria ser ignorada e apagada: erro=%q porta=%d", r.Erro, r.Porta)
	}
	if r := g.Buscar("padrao").Resumo(); r.Erro != "" {
		t.Fatalf("a primeira impressora da porta deveria escutar: %s", r.Erro)
	}
	r := g.Buscar("balcao").Resumo()
	if !strings.Contains(r.Erro, `já é usada pela impressora "Padrão"`) {
		t.Fatalf("o erro deveria dizer quem está com a porta, veio %q", r.Erro)
	}
	if r.PortaSugerida == 0 || r.PortaSugerida == porta || !strings.Contains(r.Erro, strconv.Itoa(r.PortaSugerida)) {
		t.Fatalf("deveria sugerir outra porta livre: sugestão %d, erro %q", r.PortaSugerida, r.Erro)
	}
	if !aceitaConexao(porta) {
		t.Fatal("a impressora com falha não pode derrubar a que funciona")
	}

	// O arquivo salvo não guarda mais a porta da impressora de pasta.
	b, _ := os.ReadFile(arquivo)
	var salvas []Config
	_ = json.Unmarshal(b, &salvas)
	if salvas[0].Porta != 0 {
		t.Errorf("a porta da impressora de pasta continuou no arquivo: %d", salvas[0].Porta)
	}

	// Desligar a dona não passa a porta para a repetida (o erro não pula
	// de painel), e religar devolve a porta para ela.
	g.Buscar("padrao").AlterarEstado(func(e *Estado) { e.Ligada = false }, "")
	time.Sleep(3500 * time.Millisecond)
	if r := g.Buscar("balcao").Resumo(); !strings.Contains(r.Erro, "desligada agora") {
		t.Fatalf("com a dona desligada, a repetida deveria continuar com erro claro: %q", r.Erro)
	}
	g.Buscar("padrao").AlterarEstado(func(e *Estado) { e.Ligada = true }, "")
	if r := g.Buscar("padrao").Resumo(); r.Erro != "" {
		t.Fatalf("religada, a dona deveria voltar a escutar: %q", r.Erro)
	}

	// Apagando a dona da porta, a outra assume sozinha.
	if err := g.Remover("padrao"); err != nil {
		t.Fatal(err)
	}
	esperarQue(t, 5*time.Second, "a segunda impressora assumir a porta", func() bool {
		return g.Buscar("balcao").Resumo().Erro == "" && aceitaConexao(porta)
	})
}

func TestPortaOcupadaPorOutroPrograma(t *testing.T) {
	ocupada, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ocupada.Close()
	porta := ocupada.Addr().(*net.TCPAddr).Port
	g := &Gerenciador{assinantes: map[chan Notificacao]bool{}}
	t.Cleanup(g.Encerrar)
	livre := portaLivre(t)
	outra, err := g.Criar(Config{Nome: "Etiquetas", Linguagem: ZPL, Conexao: Rede, Host: "127.0.0.1", Porta: livre, Estado: Estado{Ligada: true}})
	if err != nil || outra.Erro != "" {
		t.Fatalf("a outra impressora deveria subir normalmente: %v %s", err, outra.Erro)
	}
	r, err := g.Criar(Config{Nome: "Caixa 1", Conexao: Rede, Host: "127.0.0.1", Porta: porta, Estado: Estado{Ligada: true}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Erro, "ocupada por outro programa") || r.PortaSugerida == 0 {
		t.Fatalf("erro pouco claro ou sem sugestão: %q (sugestão %d)", r.Erro, r.PortaSugerida)
	}
	if r.PortaSugerida == livre {
		t.Fatalf("não pode sugerir a porta de outra impressora (%d)", livre)
	}
	if !aceitaConexao(livre) {
		t.Fatal("a impressora com problema derrubou a outra")
	}
	sit := g.ConferirPorta(porta, r.ID)
	if sit.Livre || !sit.Ocupada || sit.Sugestao == 0 {
		t.Fatalf("a conferência da tela deveria apontar a porta ocupada: %+v", sit)
	}
	if sit := g.ConferirPorta(livre, ""); sit.Livre || sit.UsadaPor != "Etiquetas" {
		t.Fatalf("a conferência deveria dizer que a porta é da Etiquetas: %+v", sit)
	}
	if sit := g.ConferirPorta(livre, "etiquetas"); !sit.Livre {
		t.Fatalf("editando a própria impressora, a porta dela conta como livre: %+v", sit)
	}
}

// O app fecha com conexões abertas (que ficam em TIME_WAIT) e abre de novo
// logo em seguida: a porta tem de abrir na primeira tentativa.
func TestReabrirLogoDepoisDeFechar(t *testing.T) {
	semExemplos(t)
	porta := portaLivre(t)
	arquivo := gravarConfig(t, []Config{{ID: "caixa", Nome: "Caixa 1", Conexao: Rede, Host: "127.0.0.1", Porta: porta, Estado: Estado{Ligada: true}}})
	for vez := 1; vez <= 3; vez++ {
		g, err := Novo(arquivo)
		if err != nil {
			t.Fatal(err)
		}
		if r := g.Buscar("caixa").Resumo(); r.Erro != "" {
			g.Encerrar()
			t.Fatalf("abertura %d: a porta deveria abrir na hora, veio %q", vez, r.Erro)
		}
		con, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(porta)))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = con.Write([]byte("\x10\x04\x01"))
		_ = con.SetReadDeadline(time.Now().Add(time.Second))
		_, _ = con.Read(make([]byte, 4))
		// Fecha o app com o cliente ainda conectado: quem fecha primeiro é o
		// emulador, e é ele que fica com a conexão em TIME_WAIT.
		g.Encerrar()
		con.Close()
		if !portaEstaLivre(porta) {
			t.Fatalf("abertura %d: depois de fechar, a porta continuou ocupada", vez)
		}
	}
}

func TestLigarEDesligarLiberaAPorta(t *testing.T) {
	porta := portaLivre(t)
	g := novoGerenciador(t, Config{ID: "caixa", Nome: "Caixa", Conexao: Rede, Host: "127.0.0.1", Porta: porta})
	imp := g.Buscar("caixa")
	con, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(porta)))
	if err != nil {
		t.Fatal(err)
	}
	defer con.Close()
	for vez := 0; vez < 3; vez++ {
		imp.AlterarEstado(func(e *Estado) { e.Ligada = false }, "")
		if !portaEstaLivre(porta) {
			t.Fatal("desligada, a porta tem de ficar livre para outro programa")
		}
		imp.AlterarEstado(func(e *Estado) { e.Ligada = true }, "")
		if !aceitaConexao(porta) {
			t.Fatal("religada, deveria aceitar conexão")
		}
	}
	// A conexão de antes do desligar foi derrubada, como numa impressora real.
	_ = con.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := con.Read(make([]byte, 1)); err == nil {
		t.Error("a conexão aberta antes de desligar deveria ter sido fechada")
	}
}

// Cliques rápidos no liga/desliga (ou duas telas abertas) não podem deixar
// uma porta aberta e esquecida.
func TestCliquesRapidosNaoDeixamPortaPresa(t *testing.T) {
	porta := portaLivre(t)
	g := novoGerenciador(t, Config{ID: "caixa", Nome: "Caixa", Conexao: Rede, Host: "127.0.0.1", Porta: porta})
	imp := g.Buscar("caixa")
	var todos sync.WaitGroup
	for k := 0; k < 30; k++ {
		todos.Add(1)
		go func() {
			defer todos.Done()
			imp.AlterarEstado(func(e *Estado) { e.Ligada = k%2 == 0 }, "")
		}()
	}
	todos.Wait()
	imp.AlterarEstado(func(e *Estado) { e.Ligada = true }, "")
	if r := imp.Resumo(); r.Erro != "" || !aceitaConexao(porta) {
		t.Fatalf("depois dos cliques deveria estar escutando: %q", r.Erro)
	}
	imp.AlterarEstado(func(e *Estado) { e.Ligada = false }, "")
	if !portaEstaLivre(porta) {
		t.Fatal("desligada depois dos cliques, alguma escuta ficou presa na porta")
	}
}

// Trocar rede → serial → pasta → rede fecha o que havia antes: a porta, a
// serial virtual (e o atalho em /tmp) e a vigia da pasta.
func TestTrocarConexaoLiberaOAnterior(t *testing.T) {
	porta := portaLivre(t)
	g := novoGerenciador(t, Config{ID: "troca", Nome: "Troca", Conexao: Rede, Host: "127.0.0.1", Porta: porta})
	cfg := g.Buscar("troca").Config()

	pasta := t.TempDir()
	if runtime.GOOS == "linux" {
		cfg.Conexao = Serial
		if r, err := g.Atualizar("troca", cfg); err != nil || r.Erro != "" {
			t.Fatalf("trocar para serial: %v %s", err, r.Erro)
		}
		if !portaEstaLivre(porta) {
			t.Fatal("virou serial, mas a porta TCP continuou ocupada")
		}
		if r := g.Buscar("troca").Resumo(); r.Porta != 0 {
			t.Errorf("a porta TCP não vale para a serial e deveria ser apagada, ficou %d", r.Porta)
		}
		if _, err := os.Lstat(filepath.Join(os.TempDir(), "bobina-troca")); err != nil {
			t.Fatalf("a serial virtual deveria existir: %v", err)
		}
	}

	cfg.Conexao, cfg.Pasta = Pasta, pasta
	if r, err := g.Atualizar("troca", cfg); err != nil || r.Erro != "" {
		t.Fatalf("trocar para pasta: %v %s", err, r.Erro)
	}
	if _, err := os.Lstat(filepath.Join(os.TempDir(), "bobina-troca")); !os.IsNotExist(err) {
		t.Error("virou pasta, mas o atalho da serial virtual continuou lá")
	}

	cfg.Conexao, cfg.Host, cfg.Porta = Rede, "127.0.0.1", porta
	if r, err := g.Atualizar("troca", cfg); err != nil || r.Erro != "" {
		t.Fatalf("voltar para rede: %v %s", err, r.Erro)
	}
	// A pasta antiga não é mais vigiada: o arquivo fica onde está.
	largado := filepath.Join(pasta, "depois.prn")
	if err := os.WriteFile(largado, []byte("NAO\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	if _, err := os.Stat(largado); err != nil {
		t.Error("a pasta antiga continuou sendo vigiada depois da troca")
	}
	if !aceitaConexao(porta) {
		t.Fatal("de volta à rede, deveria escutar")
	}
}

// Criar e apagar impressoras de todos os tipos, várias vezes, não deixa
// goroutine para trás nem porta ocupada.
func TestApagarNaoDeixaNadaPresoNemGoroutine(t *testing.T) {
	g := &Gerenciador{assinantes: map[chan Notificacao]bool{}}
	t.Cleanup(g.Encerrar)
	time.Sleep(100 * time.Millisecond)
	antes := runtime.NumGoroutine()
	for vez := 0; vez < 3; vez++ {
		porta := portaLivre(t)
		var ids []string
		criar := func(c Config) {
			c.Estado = Estado{Ligada: true}
			r, err := g.Criar(c)
			if err != nil || r.Erro != "" {
				t.Fatalf("criar %s: %v %s", c.Nome, err, r.Erro)
			}
			ids = append(ids, r.ID)
		}
		criar(Config{Nome: "Caixa do teste", Conexao: Rede, Host: "127.0.0.1", Porta: porta})
		criar(Config{Nome: "Etiquetas do teste", Linguagem: ZPL, Conexao: Pasta, Pasta: t.TempDir()})
		if runtime.GOOS == "linux" {
			criar(Config{Nome: "Serial do teste", Conexao: Serial})
		}
		con, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(porta)))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = con.Write([]byte("OI\n"))
		esperarTrabalhos(t, g.Buscar(ids[0]), 1)
		for _, id := range ids {
			if err := g.Remover(id); err != nil {
				t.Fatal(err)
			}
		}
		con.Close()
		if !portaEstaLivre(porta) {
			t.Fatal("apagada, a impressora de rede deixou a porta ocupada")
		}
		if _, err := os.Lstat(filepath.Join(os.TempDir(), "bobina-serial-do-teste")); !os.IsNotExist(err) {
			t.Fatal("apagada, a serial virtual deixou o atalho em /tmp")
		}
	}
	esperarQue(t, 3*time.Second, "as goroutines voltarem ao que eram", func() bool {
		return runtime.NumGoroutine() <= antes+1
	})
}

// Fechar o app com uma impressora esperando a porta liberar: a tentativa
// marcada não pode reabrir a porta depois do fechamento.
func TestFecharCancelaAsTentativas(t *testing.T) {
	ocupada, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	porta := ocupada.Addr().(*net.TCPAddr).Port
	g := &Gerenciador{assinantes: map[chan Notificacao]bool{}}
	if r, _ := g.Criar(Config{Nome: "Caixa", Conexao: Rede, Host: "127.0.0.1", Porta: porta, Estado: Estado{Ligada: true}}); r.Erro == "" {
		t.Fatal("com a porta ocupada deveria mostrar erro")
	}
	g.Encerrar()
	ocupada.Close()
	time.Sleep(3500 * time.Millisecond)
	if !portaEstaLivre(porta) {
		t.Fatal("depois de fechar, a tentativa marcada reabriu a porta")
	}
}

// Duas telas criando ao mesmo tempo na mesma porta: só uma pode passar.
func TestCriarAoMesmoTempoNaMesmaPorta(t *testing.T) {
	porta := portaLivre(t)
	g := &Gerenciador{assinantes: map[chan Notificacao]bool{}}
	t.Cleanup(g.Encerrar)
	var todos sync.WaitGroup
	var mu sync.Mutex
	criadas := 0
	for k := 0; k < 8; k++ {
		todos.Add(1)
		go func() {
			defer todos.Done()
			if _, err := g.Criar(Config{Nome: "Caixa", Conexao: Rede, Host: "127.0.0.1", Porta: porta, Estado: Estado{Ligada: true}}); err == nil {
				mu.Lock()
				criadas++
				mu.Unlock()
			}
		}()
	}
	todos.Wait()
	if criadas != 1 {
		t.Fatalf("só uma impressora poderia ficar com a porta, ficaram %d", criadas)
	}
}

func TestConfiguracaoCorrompida(t *testing.T) {
	semExemplos(t)
	arquivo := gravarConfig(t, `[{"id": "caixa", "nome": "Caixa 1",`)
	g := abrir(t, arquivo)
	avisos := g.Avisos()
	if len(avisos) != 1 || !strings.Contains(avisos[0], "corrompido") {
		t.Fatalf("deveria avisar do arquivo corrompido: %v", avisos)
	}
	copias, _ := filepath.Glob(arquivo + ".corrompido-*")
	if len(copias) != 1 {
		t.Fatal("o arquivo corrompido deveria ter sido guardado com outro nome")
	}
	if b, _ := os.ReadFile(copias[0]); !strings.Contains(string(b), "Caixa 1") {
		t.Error("a cópia guardada perdeu o conteúdo original")
	}
	if b, _ := os.ReadFile(arquivo); !json.Valid(b) {
		t.Error("o arquivo novo deveria ser um JSON válido")
	}

	// Vazio também não pode impedir de abrir.
	vazio := gravarConfig(t, "")
	if g := abrir(t, vazio); len(g.Avisos()) != 1 {
		t.Error("arquivo vazio deveria abrir com aviso")
	}
}

func TestImpressoraSemNadaConfigurado(t *testing.T) {
	semExemplos(t)
	pastaA, pastaB := t.TempDir(), t.TempDir()
	arquivo := gravarConfig(t, `[
		{"conexao": "pasta"},
		{"id": "dup", "nome": "Um", "conexao": "pasta", "pasta": "`+filepath.ToSlash(pastaA)+`"},
		{"id": "dup", "nome": "Dois", "conexao": "pasta", "pasta": "`+filepath.ToSlash(pastaB)+`"},
		null
	]`)
	g := abrir(t, arquivo)
	lista := g.Lista()
	if len(lista) != 3 {
		t.Fatalf("esperava 3 impressoras (a nula é pulada), vieram %d", len(lista))
	}
	if lista[0].Nome == "" || lista[0].ID == "" || !strings.Contains(lista[0].Erro, "nenhuma pasta") {
		t.Errorf("a impressora sem nada deveria ganhar nome, id e um erro claro: %+v", lista[0])
	}
	if lista[1].ID == lista[2].ID {
		t.Errorf("ids repetidos deixariam uma impressora inalcançável: %s", lista[1].ID)
	}
	if lista[1].Erro != "" || lista[2].Erro != "" {
		t.Errorf("as impressoras válidas tinham de subir: %q / %q", lista[1].Erro, lista[2].Erro)
	}
}

func TestPastaInexistenteESemPermissao(t *testing.T) {
	base := t.TempDir()
	nova := filepath.Join(base, "não", "existe", "fila")
	g := novoGerenciador(t, Config{ID: "prn", Nome: "PRN", Conexao: Pasta, Pasta: nova})
	if _, err := os.Stat(filepath.Join(nova, subpastaImpressos)); err != nil {
		t.Fatalf("a pasta inexistente deveria ser criada: %v", err)
	}
	// A pasta some com a impressora ligada: volta a ser criada e continua imprimindo.
	if err := os.RemoveAll(nova); err != nil {
		t.Fatal(err)
	}
	esperarQue(t, 3*time.Second, "a pasta apagada ser recriada", func() bool {
		_, err := os.Stat(nova)
		return err == nil
	})
	_ = os.WriteFile(filepath.Join(nova, "volta.prn"), []byte("VOLTOU\n"), 0o644)
	esperarTrabalhos(t, g.Buscar("prn"), 1)

	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissão de pasta não se aplica aqui")
	}
	trancada := filepath.Join(base, "trancada")
	if err := os.Mkdir(trancada, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(trancada, 0o755) })
	r, err := g.Criar(Config{Nome: "Trancada", Conexao: Pasta, Pasta: trancada, Estado: Estado{Ligada: true}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Erro, "sem permissão") {
		t.Fatalf("o erro de permissão deveria ser claro, veio %q", r.Erro)
	}
	// As outras continuam funcionando.
	_ = os.WriteFile(filepath.Join(nova, "outra.prn"), []byte("OUTRA\n"), 0o644)
	esperarTrabalhos(t, g.Buscar("prn"), 2)
}

// O contador de impressos (o visor do painel) só conta o que saiu no papel.
func TestContadorDeImpressos(t *testing.T) {
	g := novoGerenciador(t, Config{ID: "prn", Nome: "PRN", Conexao: Pasta, Pasta: t.TempDir()})
	imp := g.Buscar("prn")
	imp.Imprimir([]byte("UM\n"), "teste")
	imp.AlterarEstado(func(e *Estado) { e.SemPapel = true }, "")
	imp.Imprimir([]byte("SEM PAPEL\n"), "teste")
	imp.AlterarEstado(func(e *Estado) { e.SemPapel = false }, "")
	imp.Imprimir([]byte("DOIS\n"), "teste")
	if r := imp.Resumo(); r.Impressos != 2 || r.Trabalhos != 3 {
		t.Fatalf("esperava 2 impressos de 3 recebidos: %d de %d", r.Impressos, r.Trabalhos)
	}
	imp.Limpar()
	if r := imp.Resumo(); r.Impressos != 0 {
		t.Fatalf("limpar deveria zerar o contador, ficou %d", r.Impressos)
	}
}

// Fechar a serial virtual tem de ser imediato: antes, cada uma atrasava o
// fechamento do programa em 1 s, esperando a leitura soltar.
func TestFecharSerialVirtualNaoDemora(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("porta virtual só no Linux")
	}
	g := novoGerenciador(t, Config{ID: "rapida", Nome: "Rápida", Conexao: Serial})
	inicio := time.Now()
	g.Encerrar()
	if d := time.Since(inicio); d > 500*time.Millisecond {
		t.Fatalf("fechar a serial virtual levou %s", d)
	}
	if _, err := os.Lstat(filepath.Join(os.TempDir(), "bobina-rapida")); !os.IsNotExist(err) {
		t.Fatal("o atalho da serial virtual ficou para trás")
	}
}
