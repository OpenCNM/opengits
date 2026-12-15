import { NextRequest, NextResponse } from 'next/server';
import { getCorsHeaders } from '@/lib/constants';
import { enforceMcpAuth, enforceMcpAuthAndQuota } from '@/lib/mcp/request-guard';
import { proxyRequestToGoMcp } from '@/lib/mcp/go-proxy';

function corsHeaders() {
  return getCorsHeaders('GET, POST, OPTIONS');
}

export async function OPTIONS() {
  return new NextResponse(null, {
    status: 204,
    headers: corsHeaders(),
  });
}

export async function GET(
  request: NextRequest,
  { params }: { params: Promise<{ owner: string; repo: string }> },
) {
  const cors = corsHeaders();
  try {
    const guard = await enforceMcpAuth(request, { cors });
    if (guard.response) return guard.response;

    const { owner, repo } = await params;
    if (!owner?.trim() || !repo?.trim()) {
      return NextResponse.json({ error: 'Invalid repository parameters' }, { status: 400, headers: cors });
    }

    const targetPath = `/api/mcp/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}`;
    return await proxyRequestToGoMcp(request, targetPath, guard, { rpc: false, cors });
  } catch (error) {
    console.error('Error in GET /api/mcp/[owner]/[repo]:', error);
    return NextResponse.json({ error: 'Internal Server Error' }, { status: 500, headers: cors });
  }
}

export async function POST(
  request: NextRequest,
  { params }: { params: Promise<{ owner: string; repo: string }> },
) {
  const cors = corsHeaders();
  try {
    const guard = await enforceMcpAuthAndQuota(request, { rpc: true, cors });
    if (guard.response) return guard.response;

    const { owner, repo } = await params;
    if (!owner?.trim() || !repo?.trim()) {
      return NextResponse.json(
        { jsonrpc: '2.0', error: { code: -32602, message: 'Invalid repository parameters' }, id: null },
        { status: 400, headers: cors },
      );
    }

    const targetPath = `/api/mcp/${encodeURIComponent(owner)}/${encodeURIComponent(repo)}`;
    return await proxyRequestToGoMcp(request, targetPath, guard, {
      rpc: true,
      quotaChecked: true,
      cors,
    });
  } catch (error) {
    console.error('Error handling JSON-RPC POST in /api/mcp/[owner]/[repo]:', error);
    return NextResponse.json(
      { jsonrpc: '2.0', error: { code: -32603, message: 'Internal Server Error' }, id: null },
      { status: 500, headers: cors },
    );
  }
}
