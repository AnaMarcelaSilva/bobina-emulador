package impressora

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// servidorRede é a impressora de rede: aceita conexões TCP (a porta 9100 é o
// padrão das impressoras) e mantém cada conexão aberta enquanto o sistema
// quiser, respondendo status no meio do caminho como uma impressora real.
type servidorRede struct {
	ln       net.Listener
	mu       sync.Mutex
	conexoes map[net.Conn]bool
	parado   bool
	rodando  sync.WaitGroup // a goroutine que aceita e as que atendem
}

// ErroPorta explica por que a porta de uma impressora de rede não abriu, em
// palavras que dá para mostrar na tela, e traz uma porta livre para sugerir.
type ErroPorta struct {
	Porta    int
	Motivo   string // frase pronta para a tela
	Sugestao int    // 0 quando não achou nenhuma
}

func (e *ErroPorta) Error() string {
	if e.Sugestao > 0 {
		return fmt.Sprintf("%s Sugestão: use a porta %d, que está livre.", e.Motivo, e.Sugestao)
	}
	return e.Motivo
}

func sugestaoDoErro(err error) int {
	var ep *ErroPorta
	if errors.As(err, &ep) {
		return ep.Sugestao
	}
	return 0
}

func iniciarRede(imp *Impressora, cfg Config) (conexao, string, error) {
	endereco := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Porta))
	if cfg.Porta < 1 || cfg.Porta > 65535 {
		return nil, "", &ErroPorta{Porta: cfg.Porta, Motivo: fmt.Sprintf("A porta %d não existe: use um número de 1 a 65535.", cfg.Porta),
			Sugestao: imp.g.PortaLivre(9100, imp)}
	}
	// Duas impressoras deste Bobina na mesma porta: diz qual é a outra, em vez
	// do "address already in use" do sistema.
	if outra, escutando := imp.g.donoDaPorta(cfg.Porta, imp); outra != "" {
		motivo := fmt.Sprintf("A porta %d já é usada pela impressora %q.", cfg.Porta, outra)
		if !escutando {
			motivo = fmt.Sprintf("A porta %d já é usada pela impressora %q (desligada agora, mas a porta continua sendo dela).", cfg.Porta, outra)
		}
		return nil, "", &ErroPorta{Porta: cfg.Porta, Motivo: motivo, Sugestao: imp.g.PortaLivre(cfg.Porta+1, imp)}
	}
	// No Linux e no macOS o Go já liga o SO_REUSEADDR, então conexões antigas
	// em TIME_WAIT (do Bobina que acabou de fechar) não seguram a porta.
	ln, err := net.Listen("tcp", endereco)
	if err != nil {
		return nil, "", erroDeEscuta(imp, cfg.Porta, err)
	}
	s := &servidorRede{ln: ln, conexoes: map[net.Conn]bool{}}
	s.rodando.Add(1)
	go s.aceitar(imp)
	return s, endereco, nil
}

func erroDeEscuta(imp *Impressora, porta int, err error) error {
	e := &ErroPorta{Porta: porta}
	switch {
	case errors.Is(err, syscall.EADDRINUSE) || ehEnderecoEmUso(err):
		e.Motivo = fmt.Sprintf("A porta %d está ocupada por outro programa (pode ser outro Bobina aberto).", porta)
	case errors.Is(err, syscall.EACCES) || errors.Is(err, os.ErrPermission):
		e.Motivo = fmt.Sprintf("Sem permissão para usar a porta %d: portas abaixo de 1024 pedem administrador.", porta)
	case errors.Is(err, syscall.EADDRNOTAVAIL):
		return fmt.Errorf("este computador não tem o endereço configurado para escutar a porta %d (%v)", porta, err)
	default:
		e.Motivo = fmt.Sprintf("A porta %d não abriu (%v).", porta, err)
	}
	e.Sugestao = imp.g.PortaLivre(porta+1, imp)
	return e
}

func (s *servidorRede) aceitar(imp *Impressora) {
	defer s.rodando.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			imp.evento("erro", "Erro ao aceitar conexão: "+err.Error(), "", 0)
			// Erro passageiro (falta de descritores, por exemplo): espera um
			// pouco em vez de girar sem parar.
			time.Sleep(100 * time.Millisecond)
			continue
		}
		s.mu.Lock()
		if s.parado {
			// A conexão chegou junto com o desligar: não pode ficar aberta.
			s.mu.Unlock()
			c.Close()
			return
		}
		s.conexoes[c] = true
		s.rodando.Add(1)
		s.mu.Unlock()
		go s.atender(imp, c)
	}
}

func (s *servidorRede) atender(imp *Impressora, c net.Conn) {
	defer s.rodando.Done()
	origem := c.RemoteAddr().String()
	imp.evento("conexao", "Conexão aberta por "+origem, "", 0)
	var escritaMu sync.Mutex
	sessao := novaSessao(imp, origem, func(b []byte) error {
		escritaMu.Lock()
		defer escritaMu.Unlock()
		_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, err := c.Write(b)
		return err
	})
	buf := make([]byte, 64*1024)
	for {
		n, err := c.Read(buf)
		if n > 0 {
			sessao.Receber(append([]byte{}, buf[:n]...))
		}
		if err != nil {
			break
		}
	}
	sessao.Encerrar()
	c.Close()
	s.mu.Lock()
	delete(s.conexoes, c)
	s.mu.Unlock()
	imp.evento("conexao", "Conexão fechada por "+origem, "", 0)
}

// Parar fecha a porta e derruba as conexões abertas, como uma impressora
// que foi desligada, e espera tudo terminar: quando volta, a porta já está
// livre para outra impressora ou para o próximo Bobina.
func (s *servidorRede) Parar() {
	s.mu.Lock()
	s.parado = true
	s.ln.Close()
	for c := range s.conexoes {
		c.Close()
	}
	s.mu.Unlock()
	esperar(&s.rodando, 2*time.Second)
}

// esperar aguarda o grupo, com um limite para nunca travar quem desliga.
func esperar(g *sync.WaitGroup, limite time.Duration) bool {
	pronto := make(chan struct{})
	go func() { g.Wait(); close(pronto) }()
	select {
	case <-pronto:
		return true
	case <-time.After(limite):
		return false
	}
}
