//go:build linux

package impressora

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

// criarPortaVirtual abre um pseudo-terminal: o lado "escravo" (/dev/pts/N)
// funciona como uma porta serial para o sistema testado, e o emulador fica
// com o lado "mestre". Um atalho com nome fixo evita que o caminho mude a
// cada execução.
func criarPortaVirtual(id string) (portaVirtual, error) {
	mestre, escravo, err := pty.Open()
	if err != nil {
		return portaVirtual{}, fmt.Errorf("não foi possível criar a porta virtual: %v", err)
	}
	// Modo cru: sem eco e sem trocar \n por \r\n, como uma serial de verdade.
	if t, err := unix.IoctlGetTermios(int(escravo.Fd()), unix.TCGETS); err == nil {
		t.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
		t.Oflag &^= unix.OPOST
		t.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
		t.Cflag &^= unix.CSIZE | unix.PARENB
		t.Cflag |= unix.CS8
		_ = unix.IoctlSetTermios(int(escravo.Fd()), unix.TCSETS, t)
	}

	atalho := filepath.Join(os.TempDir(), "bobina-"+id)
	// Outro Bobina aberto (o instalado e um "go run", ou os testes) com uma
	// impressora de mesmo id: apagar o atalho dele quebraria a serial que o
	// sistema testado está usando lá. Só um atalho velho é substituído.
	if alvo, err := os.Readlink(atalho); err == nil {
		if pid := outroBobinaCom(alvo); pid != 0 {
			mestre.Close()
			escravo.Close()
			return portaVirtual{}, fmt.Errorf("o caminho %s já é a serial de outro Bobina aberto (processo %d); feche o outro ou use outra impressora", atalho, pid)
		}
	}
	_ = os.Remove(atalho)
	descricao := escravo.Name()
	if os.Symlink(escravo.Name(), atalho) == nil {
		descricao = fmt.Sprintf("%s (atalho %s)", atalho, escravo.Name())
	} else {
		atalho = ""
	}

	// O emulador mantém o lado escravo aberto, para a leitura do mestre não
	// dar erro quando o sistema testado fecha a porta. Por causa disso, a
	// marca de exclusivo (TIOCEXCL) que a biblioteca serial pede nunca sairia
	// sozinha: o vigia abaixo tira a marca quando ninguém mais está com a
	// porta aberta, como acontece numa serial de verdade.
	parada, vigiaParou := make(chan struct{}), make(chan struct{})
	nomeEscravo := escravo.Name()
	fdEscravo := int(escravo.Fd())
	go func() {
		defer close(vigiaParou)
		vigiarExclusivo(fdEscravo, nomeEscravo, parada)
	}()
	limpar := func() {
		// Espera o vigia sair antes de fechar: senão ele poderia mexer num
		// descritor já fechado (ou reaproveitado por outro arquivo).
		close(parada)
		<-vigiaParou
		escravo.Close()
		// Só apaga o atalho se ele ainda aponta para esta porta: outro Bobina
		// aberto com uma impressora de mesmo id pode ter criado o dele.
		if alvo, err := os.Readlink(atalho); atalho != "" && err == nil && alvo == nomeEscravo {
			os.Remove(atalho)
		}
	}
	return portaVirtual{rw: mestre, limpar: limpar, descricao: descricao}, nil
}

// vigiarExclusivo tira o modo exclusivo da porta quando o programa que o
// pediu já fechou a porta (ou morreu sem fechar). Enquanto ele estiver
// conectado, a exclusividade continua valendo.
//
// Pelo mesmo motivo (o emulador segura o lado escravo), respostas de status
// que o sistema pediu e não leu antes de fechar ficariam na fila e seriam
// entregues ao próximo programa que abrisse a porta, ou encheriam o buffer
// até travar a escrita. Numa serial de verdade, o que chega com a porta
// fechada se perde: o vigia descarta essa sobra quando ninguém está com a
// porta aberta.
func vigiarExclusivo(fd int, caminho string, parada <-chan struct{}) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	sobraAntes := false
	for {
		select {
		case <-parada:
			return
		case <-t.C:
		}
		exclusivo, err := unix.IoctlGetInt(fd, unix.TIOCGEXCL)
		pendente, _ := unix.IoctlGetInt(fd, unix.TIOCINQ)
		sobra := pendente > 0
		precisaOlhar := (err == nil && exclusivo != 0) || (sobra && sobraAntes)
		sobraAntes = sobra
		if !precisaOlhar || alguemComAPorta(caminho) {
			continue
		}
		if err == nil && exclusivo != 0 {
			_ = unix.IoctlSetInt(fd, unix.TIOCNXCL, 0)
		}
		if sobra {
			_ = unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH)
			sobraAntes = false
		}
	}
}

// outroBobinaCom diz qual outro processo do Bobina está segurando a porta
// (o Bobina mantém o lado escravo aberto enquanto a impressora existe).
func outroBobinaCom(caminho string) int {
	if _, err := os.Stat(caminho); err != nil {
		return 0 // a porta nem existe mais: o atalho é velho
	}
	eu := os.Getpid()
	processos, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range processos {
		var pid int
		if _, err := fmt.Sscanf(dir, "/proc/%d", &pid); err != nil || pid == eu {
			continue
		}
		nome, err := os.ReadFile(filepath.Join(dir, "comm"))
		if err != nil || !strings.HasPrefix(strings.TrimSpace(string(nome)), "bobina") {
			continue
		}
		fds, _ := os.ReadDir(filepath.Join(dir, "fd"))
		for _, f := range fds {
			if alvo, err := os.Readlink(filepath.Join(dir, "fd", f.Name())); err == nil && alvo == caminho {
				return pid
			}
		}
	}
	return 0
}

// alguemComAPorta procura, em /proc, outro processo com a porta aberta.
// Só vê os processos do mesmo usuário, que é o caso do sistema testado.
func alguemComAPorta(caminho string) bool {
	eu := os.Getpid()
	processos, _ := filepath.Glob("/proc/[0-9]*/fd")
	for _, dir := range processos {
		var pid int
		if _, err := fmt.Sscanf(dir, "/proc/%d/fd", &pid); err != nil || pid == eu {
			continue
		}
		fds, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, f := range fds {
			if alvo, err := os.Readlink(filepath.Join(dir, f.Name())); err == nil && alvo == caminho {
				return true
			}
		}
	}
	return false
}
