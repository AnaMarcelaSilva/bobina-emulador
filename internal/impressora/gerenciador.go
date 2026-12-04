package impressora

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Notificacao é enviada para a tela a cada mudança (via Server-Sent Events).
type Notificacao struct {
	Tipo       string `json:"tipo"` // impressora, removida, trabalho, evento, limpa
	Impressora string `json:"impressora"`
	Dados      any    `json:"dados,omitempty"`
}

// Gerenciador cuida de todas as impressoras e do arquivo de configuração.
type Gerenciador struct {
	arquivo string

	// alterando deixa criar, alterar e remover um de cada vez: assim duas
	// telas (ou dois testes) não passam pela validação com a mesma porta.
	alterando sync.Mutex
	salvando  sync.Mutex
	encerrado atomic.Bool

	mu          sync.Mutex
	impressoras []*Impressora
	avisos      []string // problemas da inicialização, para a tela mostrar

	assinantesMu sync.Mutex
	assinantes   map[chan Notificacao]bool

	ultimoID atomic.Int64
}

// Novo carrega a configuração (ou cria as impressoras de exemplo na primeira
// vez) e liga todas. Um arquivo corrompido não impede o programa de abrir:
// ele é guardado com outro nome e o Bobina começa com os exemplos.
func Novo(arquivo string) (*Gerenciador, error) {
	g := &Gerenciador{arquivo: arquivo, assinantes: map[chan Notificacao]bool{}}
	var cfgs []*Config // ponteiros: um "null" perdido no arquivo é pulado
	conteudo, err := os.ReadFile(arquivo)
	switch {
	case errors.Is(err, os.ErrNotExist):
		cfgs = ponteiros(criarExemplos())
	case err != nil:
		return nil, fmt.Errorf("não foi possível ler a configuração %s: %w", arquivo, err)
	default:
		if errJSON := json.Unmarshal(conteudo, &cfgs); errJSON != nil || len(bytes.TrimSpace(conteudo)) == 0 {
			if errJSON == nil {
				errJSON = errors.New("arquivo vazio")
			}
			copia := fmt.Sprintf("%s.corrompido-%s", arquivo, time.Now().Format("20060102-150405"))
			if errRen := os.Rename(arquivo, copia); errRen != nil {
				return nil, fmt.Errorf("o arquivo %s não é uma configuração válida (%v) e não deu para guardar uma cópia: %w", arquivo, errJSON, errRen)
			}
			g.avisos = append(g.avisos, fmt.Sprintf("O arquivo de configuração estava corrompido (%v). Ele foi guardado em %s e o Bobina começou com as impressoras de exemplo.", errJSON, copia))
			cfgs = ponteiros(criarExemplos())
		}
	}
	for _, p := range cfgs {
		if p == nil {
			continue
		}
		c := completar(*p)
		if strings.TrimSpace(c.Nome) == "" {
			c.Nome = "Impressora"
		}
		// Sem id, ou com id repetido, a segunda ficaria inalcançável pela API.
		if c.ID == "" || g.Buscar(c.ID) != nil {
			c.ID = g.novoIDPara(c.Nome)
		}
		g.impressoras = append(g.impressoras, &Impressora{g: g, cfg: c})
	}
	// Uma impressora que não abre (porta ocupada, pasta sem permissão) só
	// mostra o erro no painel dela; as outras sobem normalmente.
	for _, i := range g.impressoras {
		i.iniciar()
	}
	g.salvar()
	return g, nil
}

// Avisos são problemas encontrados ao abrir (arquivo corrompido, por exemplo).
func (g *Gerenciador) Avisos() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string{}, g.avisos...)
}

// criarExemplos é trocado nos testes, para não abrir as portas de verdade.
var criarExemplos = exemplos

func ponteiros(cfgs []Config) []*Config {
	r := make([]*Config, len(cfgs))
	for k := range cfgs {
		r[k] = &cfgs[k]
	}
	return r
}

// exemplos são as impressoras criadas na primeira execução: uma de cupom e
// uma de etiqueta na rede e, no Linux, uma de cupom numa serial virtual.
func exemplos() []Config {
	ligada := Estado{Ligada: true, Respostas: RespondeTodos}
	r := []Config{
		{ID: "cupom-rede", Nome: "Cupom (rede)", Cor: "#0ea5e9", Linguagem: ESCPOS, Conexao: Rede,
			Host: "0.0.0.0", Porta: 9100, LarguraPapel: 80, Colunas: 48, PaginaCodigo: 2, Estado: ligada},
		{ID: "etiqueta-rede", Nome: "Etiqueta (rede)", Cor: "#a855f7", Linguagem: ZPL, Conexao: Rede,
			Host: "0.0.0.0", Porta: 9101, Dpmm: 8, LarguraMM: 60, AlturaMM: 40, Estado: ligada},
	}
	if runtime.GOOS == "linux" {
		r = append(r, Config{ID: "cupom-serial", Nome: "Cupom (serial)", Cor: "#f59e0b", Linguagem: ESCPOS, Conexao: Serial,
			Baud: 9600, LarguraPapel: 80, Colunas: 42, PaginaCodigo: 2, Estado: ligada})
	}
	return r
}

// completar preenche o que faltar com valores que funcionam e apaga o que
// não vale para a conexão escolhida (a porta TCP de uma impressora serial,
// por exemplo, que confundia a conferência de porta repetida).
func completar(c Config) Config {
	if c.Linguagem == "" {
		c.Linguagem = ESCPOS
	}
	if c.Conexao == "" {
		c.Conexao = Rede
	}
	if c.Conexao != Rede {
		c.Host, c.Porta = "", 0
	}
	if c.Conexao != Serial {
		c.Serial, c.Baud = "", 0
	}
	if c.Conexao != Pasta {
		c.Pasta = ""
	}
	if c.Conexao == Rede {
		if c.Host == "" {
			c.Host = "0.0.0.0"
		}
		if c.Porta == 0 {
			c.Porta = 9100
		}
	}
	if c.Conexao == Serial && c.Baud == 0 {
		c.Baud = 9600
	}
	if c.Linguagem == ESCPOS {
		if c.LarguraPapel == 0 {
			c.LarguraPapel = 80
		}
		if c.Colunas == 0 {
			c.Colunas = map[bool]int{true: 32, false: 48}[c.LarguraPapel <= 60]
		}
	} else {
		if c.Dpmm == 0 {
			c.Dpmm = 8
		}
		if c.LarguraMM == 0 {
			c.LarguraMM = 100
		}
		if c.AlturaMM == 0 {
			c.AlturaMM = 150
		}
	}
	if c.Estado.Respostas == "" {
		c.Estado.Respostas = RespondeTodos
	}
	if c.Cor == "" {
		c.Cor = "#10b981"
	}
	return c
}

func (g *Gerenciador) proximoID() int64 { return g.ultimoID.Add(1) }

// Lista devolve o resumo de todas as impressoras, na ordem em que foram criadas.
func (g *Gerenciador) Lista() []Resumo {
	g.mu.Lock()
	imps := append([]*Impressora{}, g.impressoras...)
	g.mu.Unlock()
	r := make([]Resumo, 0, len(imps))
	for _, i := range imps {
		r = append(r, i.Resumo())
	}
	return r
}

// Buscar encontra uma impressora pelo id.
func (g *Gerenciador) Buscar(id string) *Impressora {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, i := range g.impressoras {
		if i.Config().ID == id {
			return i
		}
	}
	return nil
}

// validar confere a configuração e se a porta não está em uso por outra impressora.
func (g *Gerenciador) validar(c Config, ignorar string) error {
	if strings.TrimSpace(c.Nome) == "" {
		return errors.New("dê um nome para a impressora")
	}
	if c.Linguagem != ESCPOS && c.Linguagem != ZPL {
		return fmt.Errorf("linguagem inválida: %q", c.Linguagem)
	}
	switch c.Conexao {
	case Rede:
		if c.Porta < 1 || c.Porta > 65535 {
			return fmt.Errorf("a porta %d não existe: use um número de 1 a 65535", c.Porta)
		}
	case Serial:
		if c.Serial == "" && runtime.GOOS != "linux" {
			return errors.New("a porta serial virtual só é criada no Linux; no Windows, crie um par de portas com o com0com e informe uma delas")
		}
	case Pasta:
		if strings.TrimSpace(c.Pasta) == "" {
			return errors.New("informe a pasta onde os arquivos .prn vão chegar")
		}
	default:
		return fmt.Errorf("conexão inválida: %q", c.Conexao)
	}
	for _, outra := range g.Lista() {
		if outra.ID == ignorar {
			continue
		}
		if c.Conexao == Rede && outra.Conexao == Rede && c.Porta == outra.Porta {
			return fmt.Errorf("a porta %d já é usada pela impressora %q; a %d está livre", c.Porta, outra.Nome, g.PortaLivre(c.Porta+1, g.Buscar(ignorar)))
		}
		if c.Conexao == Serial && outra.Conexao == Serial && c.Serial != "" && c.Serial == outra.Serial {
			return fmt.Errorf("a porta %s já é usada pela impressora %q", c.Serial, outra.Nome)
		}
		if c.Conexao == Pasta && outra.Conexao == Pasta && caminhoPasta(c.Pasta) == caminhoPasta(outra.Pasta) {
			return fmt.Errorf("a pasta %s já é usada pela impressora %q", c.Pasta, outra.Nome)
		}
	}
	return nil
}

var naoSlug = regexp.MustCompile(`[^a-z0-9]+`)

func (g *Gerenciador) novoIDPara(nome string) string {
	base := strings.Trim(naoSlug.ReplaceAllString(strings.ToLower(semAcento(nome)), "-"), "-")
	if base == "" {
		base = "impressora"
	}
	id := base
	for n := 2; g.Buscar(id) != nil; n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	return id
}

func semAcento(s string) string {
	return strings.NewReplacer("á", "a", "à", "a", "â", "a", "ã", "a", "é", "e", "ê", "e", "í", "i",
		"ó", "o", "ô", "o", "õ", "o", "ú", "u", "ç", "c").Replace(s)
}

// Criar adiciona uma impressora e já liga.
func (g *Gerenciador) Criar(c Config) (Resumo, error) {
	g.alterando.Lock()
	defer g.alterando.Unlock()
	c = completar(c)
	if err := g.validar(c, ""); err != nil {
		return Resumo{}, err
	}
	c.ID = g.novoIDPara(c.Nome)
	i := &Impressora{g: g, cfg: c}
	g.mu.Lock()
	g.impressoras = append(g.impressoras, i)
	g.mu.Unlock()
	i.iniciar()
	g.salvar()
	return i.Resumo(), nil
}

// Atualizar troca a configuração e reinicia a conexão. O estado do painel
// (sem papel etc.) é mantido.
func (g *Gerenciador) Atualizar(id string, c Config) (Resumo, error) {
	g.alterando.Lock()
	defer g.alterando.Unlock()
	i := g.Buscar(id)
	if i == nil {
		return Resumo{}, fmt.Errorf("impressora %q não encontrada", id)
	}
	atual := i.Config()
	c.ID = id
	c.Estado = atual.Estado
	c = completar(c)
	if err := g.validar(c, id); err != nil {
		return Resumo{}, err
	}
	// Fecha a conexão antiga (porta, serial virtual ou vigia da pasta) antes
	// de abrir a nova, mesmo quando só mudou o nome.
	i.reiniciar(func() {
		i.mu.Lock()
		// O estado pode ter mudado enquanto a validação rodava.
		c.Estado = i.cfg.Estado
		i.cfg = c
		i.mu.Unlock()
		i.evento("estado", "Configuração alterada", "", 0)
	})
	g.salvar()
	return i.Resumo(), nil
}

// Remover desliga e apaga a impressora.
func (g *Gerenciador) Remover(id string) error {
	g.alterando.Lock()
	defer g.alterando.Unlock()
	i := g.Buscar(id)
	if i == nil {
		return fmt.Errorf("impressora %q não encontrada", id)
	}
	i.mu.Lock()
	i.removida = true
	i.mu.Unlock()
	i.parar()
	g.mu.Lock()
	for k, outra := range g.impressoras {
		if outra == i {
			g.impressoras = append(g.impressoras[:k], g.impressoras[k+1:]...)
			break
		}
	}
	g.mu.Unlock()
	g.salvar()
	g.publicar(Notificacao{Tipo: "removida", Impressora: id})
	return nil
}

// Trabalho procura um trabalho pelo id em todas as impressoras.
func (g *Gerenciador) Trabalho(id int64) *Trabalho {
	g.mu.Lock()
	imps := append([]*Impressora{}, g.impressoras...)
	g.mu.Unlock()
	for _, i := range imps {
		for _, t := range i.Trabalhos() {
			if t.ID == id {
				return t
			}
		}
	}
	return nil
}

// Encerrar desliga todas as conexões (ao fechar o programa): portas, seriais
// virtuais e vigias de pasta. Tentativas de religar que estavam marcadas
// desistem. Pode ser chamado mais de uma vez.
func (g *Gerenciador) Encerrar() {
	g.encerrado.Store(true)
	g.mu.Lock()
	imps := append([]*Impressora{}, g.impressoras...)
	g.mu.Unlock()
	var todas sync.WaitGroup
	for _, i := range imps {
		todas.Add(1)
		go func() {
			defer todas.Done()
			i.parar()
		}()
	}
	todas.Wait()
}

// donoDaPorta diz qual outra impressora deste Bobina fica com a porta: a que
// está escutando nela agora ou, se nenhuma está, a que vem antes na lista.
// Assim, desligar a dona não passa a porta para a repetida (o erro não fica
// pulando de um painel para o outro); só apagar a dona ou trocar a porta de
// uma das duas resolve. escutando diz se a dona está com a porta aberta.
func (g *Gerenciador) donoDaPorta(porta int, imp *Impressora) (nome string, escutando bool) {
	g.mu.Lock()
	imps := append([]*Impressora{}, g.impressoras...)
	g.mu.Unlock()
	antes := true // as impressoras antes de imp na lista
	for _, i := range imps {
		if i == imp {
			antes = false
			continue
		}
		i.mu.Lock()
		mesma := i.cfg.Conexao == Rede && i.cfg.Porta == porta && !i.removida
		aberta := mesma && i.con != nil
		n := i.cfg.Nome
		i.mu.Unlock()
		if aberta {
			return n, true
		}
		if mesma && antes && nome == "" {
			nome = n
		}
	}
	return nome, false
}

// PortaLivre procura, a partir de "desde", uma porta que nenhuma outra
// impressora configurou e que o sistema deixa abrir agora. Devolve 0 se não
// achar nas próximas 200.
func (g *Gerenciador) PortaLivre(desde int, exceto *Impressora) int {
	if desde < 1024 {
		desde = 9100
	}
	usadas := map[int]bool{}
	for _, r := range g.Lista() {
		if (exceto == nil || r.ID != exceto.Config().ID) && r.Conexao == Rede {
			usadas[r.Porta] = true
		}
	}
	for p := desde; p < desde+200 && p <= 65535; p++ {
		if !usadas[p] && PortaAbre(p) {
			return p
		}
	}
	return 0
}

// PortaAbre testa se dá para escutar na porta agora (em todas as interfaces,
// que é o padrão das impressoras de rede).
func PortaAbre(porta int) bool {
	ln, err := net.Listen("tcp", net.JoinHostPort("0.0.0.0", strconv.Itoa(porta)))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

// SituacaoPorta é a resposta da tela de configuração ao digitar uma porta.
type SituacaoPorta struct {
	Porta    int    `json:"porta"`
	Livre    bool   `json:"livre"`
	UsadaPor string `json:"usadaPor,omitempty"` // outra impressora deste Bobina
	Ocupada  bool   `json:"ocupada,omitempty"`  // outro programa
	Sugestao int    `json:"sugestao,omitempty"`
}

// ConferirPorta diz se a porta serve para a impressora "ignorar" (vazio na
// impressora nova): ninguém deste Bobina configurou e nenhum programa usa.
func (g *Gerenciador) ConferirPorta(porta int, ignorar string) SituacaoPorta {
	r := SituacaoPorta{Porta: porta}
	exceto := g.Buscar(ignorar)
	for _, outra := range g.Lista() {
		if outra.ID != ignorar && outra.Conexao == Rede && outra.Porta == porta {
			r.UsadaPor = outra.Nome // a primeira da lista, que é a dona da porta
			break
		}
	}
	if r.UsadaPor == "" {
		// A própria impressora já escutando nessa porta conta como livre.
		propria := false
		if exceto != nil {
			exceto.mu.Lock()
			propria = exceto.con != nil && exceto.cfg.Conexao == Rede && exceto.cfg.Porta == porta
			exceto.mu.Unlock()
		}
		r.Ocupada = porta < 1 || porta > 65535 || (!propria && !PortaAbre(porta))
	}
	r.Livre = r.UsadaPor == "" && !r.Ocupada
	if !r.Livre {
		r.Sugestao = g.PortaLivre(max(porta+1, 9100), exceto)
	}
	return r
}

// caminhoPasta expande o "~" para comparar pastas iguais escritas diferente.
func caminhoPasta(p string) string {
	p = strings.TrimSpace(p)
	if strings.HasPrefix(p, "~") {
		if casa, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(casa, strings.TrimPrefix(p, "~"))
		}
	}
	return filepath.Clean(p)
}

func (g *Gerenciador) salvar() {
	if g.arquivo == "" {
		return
	}
	g.salvando.Lock()
	defer g.salvando.Unlock()
	g.mu.Lock()
	cfgs := make([]Config, 0, len(g.impressoras))
	for _, i := range g.impressoras {
		cfgs = append(cfgs, i.Config())
	}
	g.mu.Unlock()
	b, _ := json.MarshalIndent(cfgs, "", "  ")
	err := os.MkdirAll(filepath.Dir(g.arquivo), 0o755)
	if err == nil {
		tmp := g.arquivo + ".tmp"
		if err = os.WriteFile(tmp, b, 0o644); err == nil {
			err = os.Rename(tmp, g.arquivo)
		}
	}
	if err != nil {
		log.Printf("não foi possível salvar a configuração em %s: %v", g.arquivo, err)
	}
}

// Assinar recebe as notificações até chamar a função devolvida.
func (g *Gerenciador) Assinar() (<-chan Notificacao, func()) {
	ch := make(chan Notificacao, 256)
	g.assinantesMu.Lock()
	g.assinantes[ch] = true
	g.assinantesMu.Unlock()
	return ch, func() {
		g.assinantesMu.Lock()
		if g.assinantes[ch] {
			delete(g.assinantes, ch)
			close(ch)
		}
		g.assinantesMu.Unlock()
	}
}

func (g *Gerenciador) publicar(n Notificacao) {
	g.assinantesMu.Lock()
	defer g.assinantesMu.Unlock()
	for ch := range g.assinantes {
		select {
		case ch <- n:
		default: // tela lenta: perde a notificação em vez de travar a impressora
		}
	}
}
