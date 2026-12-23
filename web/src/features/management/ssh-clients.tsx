import { useEffect, useState } from "react";
import { api } from "../../services/api";

type SSHClient = {
  id: string;
  name: string;
  node_id: string;
  created: number;
  expires: number;
};

export function SSHClients() {
  const [clients, setClients] = useState<SSHClient[]>([]);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState("");
  const load = async () => {
    const result = await api<{ clients: SSHClient[] }>("/ssh/clients");
    setClients(result.clients);
  };
  useEffect(() => {
    void load().catch((e) => setError((e as Error).message));
  }, []);
  const revoke = async (client: SSHClient) => {
    if (!window.confirm(`撤销 ${client.name} 的 SSH 访问？现有连接将立即断开。`)) return;
    setBusy(client.id);
    setError("");
    try {
      await api(`/ssh/clients/${client.id}`, { method: "DELETE" });
      await load();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy("");
    }
  };
  return (
    <section className="management-setting">
      <h3>SSH 客户端</h3>
      <p className="modal-description">CLI 登录后会显示在这里。节点权限与过期时间在创建时确定。</p>
      {error && <p role="alert">{error}</p>}
      {clients.length === 0 && <p className="modal-description">暂无已授权客户端</p>}
      {clients.map((client) => (
        <div key={client.id}>
          <p>{client.name} · {client.node_id === "*" ? "全部节点" : `节点 ${client.node_id}`}</p>
          <p className="modal-description">有效期至 {new Date(client.expires * 1000).toLocaleString()}</p>
          <button className="secondary" disabled={!!busy} onClick={() => void revoke(client)}>撤销</button>
        </div>
      ))}
    </section>
  );
}
